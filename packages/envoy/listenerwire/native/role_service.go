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

// RoleControlClaimRequest is a listener's claim of a role for the session that it delegates.
// ControlID names one HTTP request across the listener's own retries of it, and ClientInstanceID
// the claiming process, empty for a session that names none. IfClaimRevision is nil for a claim
// with no revision condition, and 0 for one that requires that the role has no claim record.
// RegisteredAt is in Unix milliseconds, nil when the claim states no registration.
type RoleControlClaimRequest struct {
	ControlID          string
	AttemptID          string
	Role               string
	Project            string
	ClientInstanceID   string
	Soft               bool
	PreviousSessionID  string
	IfClaimRevision    *uint64
	IfHolderIsClaimant bool
	RegisteredAt       *uint64
	Authority          RoleRequestAuthority
}

// RoleControlReleaseRequest is a listener's release of a role for the session that it delegates.
// HolderEpoch is 0 when the release states no holder epoch, as in an unsubscribe's holder_epochs,
// and the wire then leaves it out.
type RoleControlReleaseRequest struct {
	ControlID        string
	AttemptID        string
	Role             string
	Project          string
	ClientInstanceID string
	Force            bool
	HandsBack        bool
	HolderEpoch      uint64
	Authority        RoleRequestAuthority
}

// RoleControlAnswer is the service's answer to a claim or a release. Result is the recorded
// result of the legacy operation, unchanged.
type RoleControlAnswer struct {
	ControlID    string
	Outcome      string
	Result       string
	Reason       string
	RetryAfterMS uint64
}

// RoleControlExecuteRequest asks a trusted listener to run one legacy CONTROL operation or reset.
// Its Kind sets which of the fields after Deadline it states: AdmissionKey, ControlID, AttemptID
// and Command for a control, Command alone for a renewal, reap or takeover, Clears for a clearing
// reset and ActivationID for a move reset.
type RoleControlExecuteRequest struct {
	Kind         string
	Generation   uint64
	Role         string
	Project      string
	OperationID  string
	Deadline     time.Time
	AdmissionKey string
	ControlID    string
	AttemptID    string
	Command      string
	Clears       string
	ActivationID string
}

// RoleExecuteMessage is a message on RoleExecuteSubject. Exactly one arm is set.
type RoleExecuteMessage struct {
	Send    *RoleExecuteRequest
	Control *RoleControlExecuteRequest
}

// RoleControlStartRequest asks for the one permission to run an operation. ExecutorAttempt is the
// id of the executor's physical connection, and Instance of its process, which no restart repeats.
// AdmissionKey is set for a control alone, and Clears for a clearing reset alone.
type RoleControlStartRequest struct {
	Generation      uint64
	Role            string
	Project         string
	Kind            string
	OperationID     string
	ExecutorAttempt string
	Instance        string
	AdmissionKey    string
	Clears          string
	Authority       RoleRequestAuthority
}

// RoleControlResultRequest reports the real result of an operation. AdmissionKey and AttemptID,
// the original attempt, are set for a control alone.
type RoleControlResultRequest struct {
	Generation      uint64
	Role            string
	Project         string
	Kind            string
	OperationID     string
	ExecutorAttempt string
	Instance        string
	AdmissionKey    string
	AttemptID       string
	Result          string
	Authority       RoleRequestAuthority
}

// RoleExecutorEndedRequest reports that the process Instance closed the physical connection
// ExecutorAttempt.
type RoleExecutorEndedRequest struct {
	ExecutorAttempt string
	Instance        string
	Authority       RoleRequestAuthority
}

// RoleCompletionMessage is a message on a listener's RoleCompletionSubject. Exactly one arm is
// set.
type RoleCompletionMessage struct {
	Send          *RoleCompletionRequest
	ControlStart  *RoleControlStartRequest
	ControlResult *RoleControlResultRequest
	ExecutorEnded *RoleExecutorEndedRequest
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

var roleExecuteMessageKinds = slices.Concat(roleActionKinds, roleControlExecuteKinds)

var roleControlOperationKinds = []string{
	RoleControlKindControl, RoleControlKindRenewal, RoleControlKindReap, RoleControlKindTakeover,
	RoleControlKindClearingReset,
}

var roleControlRequestFields = []string{
	"protocol", "control_id", "attempt_id", "role", "project", "client_instance_id", "authority",
}

var roleControlExecuteFields = []string{
	"protocol", "kind", "generation", "role", "project", "operation_id", "deadline",
}

var roleControlExecuteOperands = map[string][]string{
	RoleControlKindControl:       {"admission_key", "control_id", "attempt_id", "command"},
	RoleControlKindRenewal:       {"command"},
	RoleControlKindReap:          {"command"},
	RoleControlKindTakeover:      {"command"},
	RoleControlKindClearingReset: {"clears"},
	RoleControlKindMoveReset:     {"activation_id"},
}

var roleExecutorFields = []string{"protocol", "callback", "executor_attempt", "instance", "authority"}

var roleControlStartFields = slices.Concat(roleExecutorFields, []string{
	"generation", "role", "project", "kind", "operation_id",
})

var roleControlStartOperands = map[string][]string{
	RoleControlKindControl:       {"admission_key"},
	RoleControlKindClearingReset: {"clears"},
}

var roleControlResultFields = slices.Concat(roleControlStartFields, []string{"result"})

var roleControlResultOperands = map[string][]string{
	RoleControlKindControl: {"admission_key", "attempt_id"},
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

// RoleClaimSubject is a caller's role claim subject.
func RoleClaimSubject(kind, identity, contextID string) (string, error) {
	return RoleServiceSubject(RoleClaimVerb, kind, identity, contextID)
}

// RoleReleaseSubject is a caller's role release subject.
func RoleReleaseSubject(kind, identity, contextID string) (string, error) {
	return RoleServiceSubject(RoleReleaseVerb, kind, identity, contextID)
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
		var optional []string
		switch answer.Reason {
		case RoleSendRefusalHolderLapsed:
			required = append(required, "holder")
			answer.Holder = readRoleSendHolder(r.object("holder", r.fields["holder"]))
		case RoleSendRefusalSessionStopped:
			optional = append(optional, "holder")
			if r.has("holder") {
				answer.Holder = readRoleSendHolder(r.object("holder", r.fields["holder"]))
			}
		}
		r.keys(required, optional...)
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

func readRoleCompletionAuthority(r *recordReader) RoleRequestAuthority {
	authority := readRoleAuthority(r.object("authority", r.fields["authority"]))
	if authority.Ceiling == nil || authority.Delegated != nil {
		r.fail("a completion states its listener's ceiling and no delegation")
	}
	return authority
}

func readRoleCompletion(r *recordReader) RoleCompletionRequest {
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
	request.Authority = readRoleCompletionAuthority(r)
	if request.Outcome == RoleCompletionBinding && r.failed() == nil {
		binding := readRecord("role execution binding", request.Binding, RoleServiceAnswerMaxBytes)
		if digest := binding.matching("digest", isDigestHex, "a digest"); binding.failed() != nil || digest != request.Action.PublicationDigest {
			r.fail("binding does not name the action's publication digest")
		}
	}
	if r.has("duplicate_at") {
		request.DuplicateAt = r.time("duplicate_at")
	}
	return request
}

// DecodeRoleCompletionRequest strictly decodes a completion. It checks only that a binding names
// the action's digest: the service decodes the binding with rolelease.DecodeFenceBinding.
func DecodeRoleCompletionRequest(raw []byte) (RoleCompletionRequest, error) {
	r := readRecord("role completion request", raw, RoleServiceRequestMaxBytes)
	request := readRoleCompletion(r)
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

func setRoleText(wire map[string]any, key, value string) {
	if value != "" {
		wire[key] = value
	}
}

func encodeRoleRecord[T any](wire map[string]any, decode func([]byte) (T, error), texts ...string) ([]byte, error) {
	body, err := encodeRecord(wire, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := decode(body); err != nil {
		return nil, err
	}
	return body, nil
}

type roleControlRequest struct {
	controlID        string
	attemptID        string
	role             string
	project          string
	clientInstanceID string
	authority        RoleRequestAuthority
}

func readRoleControlRequest(r *recordReader, required []string, optional ...string) roleControlRequest {
	r.keys(slices.Concat(roleControlRequestFields, required), optional...)
	r.protocol(RoleServiceProtocol)
	request := roleControlRequest{
		controlID:        r.text("control_id", RoleServiceTextMaxBytes, true),
		attemptID:        r.text("attempt_id", RoleServiceTextMaxBytes, true),
		clientInstanceID: r.text("client_instance_id", PresenceClientInstanceIDMaxBytes, false),
		authority:        readRoleAuthority(r.object("authority", r.fields["authority"])),
	}
	request.role, request.project = readExecuteRoleProject(r)
	if request.authority.Ceiling == nil || request.authority.Delegated == nil || request.authority.Delegated.Kind != RoleCallerSession {
		r.fail("a CONTROL request states its listener's ceiling and the session that it delegates")
	}
	return request
}

func (request roleControlRequest) wire() (map[string]any, error) {
	authority, err := EncodeRoleRequestAuthority(request.authority)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"protocol":           RoleServiceProtocol,
		"control_id":         request.controlID,
		"attempt_id":         request.attemptID,
		"role":               request.role,
		"project":            request.project,
		"client_instance_id": request.clientInstanceID,
		"authority":          json.RawMessage(authority),
	}, nil
}

// DecodeRoleControlClaimRequest strictly decodes a listener's role claim.
func DecodeRoleControlClaimRequest(raw []byte) (RoleControlClaimRequest, error) {
	r := readRecord("role control claim", raw, RoleServiceRequestMaxBytes)
	common := readRoleControlRequest(r, []string{"soft"}, "previous_session_id", "if_claim_revision", "if_holder_is_claimant", "registered_at")
	request := RoleControlClaimRequest{
		ControlID:        common.controlID,
		AttemptID:        common.attemptID,
		Role:             common.role,
		Project:          common.project,
		ClientInstanceID: common.clientInstanceID,
		Soft:             r.boolean("soft"),
		Authority:        common.authority,
	}
	if r.has("previous_session_id") {
		request.PreviousSessionID = r.session("previous_session_id")
	}
	if r.has("if_claim_revision") {
		request.IfClaimRevision = new(r.integer("if_claim_revision", JSONSequenceMax))
	}
	if r.has("if_holder_is_claimant") {
		request.IfHolderIsClaimant = r.boolean("if_holder_is_claimant")
		switch {
		case request.IfClaimRevision != nil:
			r.fail("if_claim_revision beside if_holder_is_claimant")
		case !request.IfHolderIsClaimant:
			r.fail("if_holder_is_claimant is not true")
		}
	}
	if r.has("registered_at") {
		request.RegisteredAt = new(r.integer("registered_at", JSONSequenceMax))
	}
	if err := r.failed(); err != nil {
		return RoleControlClaimRequest{}, err
	}
	return request, nil
}

// EncodeRoleControlClaimRequest encodes a claim that DecodeRoleControlClaimRequest takes back.
func EncodeRoleControlClaimRequest(request RoleControlClaimRequest) ([]byte, error) {
	wire, err := roleControlRequest{
		controlID:        request.ControlID,
		attemptID:        request.AttemptID,
		role:             request.Role,
		project:          request.Project,
		clientInstanceID: request.ClientInstanceID,
		authority:        request.Authority,
	}.wire()
	if err != nil {
		return nil, err
	}
	wire["soft"] = request.Soft
	setRoleText(wire, "previous_session_id", request.PreviousSessionID)
	if request.IfClaimRevision != nil {
		wire["if_claim_revision"] = *request.IfClaimRevision
	}
	if request.IfHolderIsClaimant {
		wire["if_holder_is_claimant"] = true
	}
	if request.RegisteredAt != nil {
		wire["registered_at"] = *request.RegisteredAt
	}
	return encodeRoleRecord(wire, DecodeRoleControlClaimRequest, request.ControlID, request.AttemptID, request.ClientInstanceID)
}

// DecodeRoleControlReleaseRequest strictly decodes a listener's role release.
func DecodeRoleControlReleaseRequest(raw []byte) (RoleControlReleaseRequest, error) {
	r := readRecord("role control release", raw, RoleServiceRequestMaxBytes)
	common := readRoleControlRequest(r, []string{"force", "hands_back"}, "holder_epoch")
	request := RoleControlReleaseRequest{
		ControlID:        common.controlID,
		AttemptID:        common.attemptID,
		Role:             common.role,
		Project:          common.project,
		ClientInstanceID: common.clientInstanceID,
		Force:            r.boolean("force"),
		HandsBack:        r.boolean("hands_back"),
		Authority:        common.authority,
	}
	if r.has("holder_epoch") {
		request.HolderEpoch = r.integerWithin("holder_epoch", 1, JSONSequenceMax)
	}
	if err := r.failed(); err != nil {
		return RoleControlReleaseRequest{}, err
	}
	return request, nil
}

// EncodeRoleControlReleaseRequest encodes a release that DecodeRoleControlReleaseRequest takes
// back.
func EncodeRoleControlReleaseRequest(request RoleControlReleaseRequest) ([]byte, error) {
	wire, err := roleControlRequest{
		controlID:        request.ControlID,
		attemptID:        request.AttemptID,
		role:             request.Role,
		project:          request.Project,
		clientInstanceID: request.ClientInstanceID,
		authority:        request.Authority,
	}.wire()
	if err != nil {
		return nil, err
	}
	wire["force"] = request.Force
	wire["hands_back"] = request.HandsBack
	if request.HolderEpoch != 0 {
		wire["holder_epoch"] = request.HolderEpoch
	}
	return encodeRoleRecord(wire, DecodeRoleControlReleaseRequest, request.ControlID, request.AttemptID, request.ClientInstanceID)
}

// DecodeRoleControlAnswer strictly decodes the answer to a claim or a release.
func DecodeRoleControlAnswer(raw []byte) (RoleControlAnswer, error) {
	r := readRecord("role control answer", raw, RoleControlAnswerMaxBytes)
	answer := RoleControlAnswer{Outcome: r.word("outcome", roleControlOutcomes)}
	required := []string{"protocol", "control_id", "outcome"}
	switch answer.Outcome {
	case RoleControlOutcomeDone:
		r.keys(append(required, "result"))
		answer.Result = r.text("result", RoleServiceAnswerMaxBytes, true)
	case RoleControlOutcomeRefused:
		r.keys(append(required, "reason"))
		answer.Reason = r.text("reason", RoleServiceTextMaxBytes, true)
	case RoleControlOutcomeUnavailable:
		r.keys(append(required, "retry_after_ms"), "reason")
		answer.RetryAfterMS = r.integerWithin("retry_after_ms", 1, JSONSequenceMax)
		if r.has("reason") {
			answer.Reason = r.word("reason", roleControlUnavailableReasons)
		}
	}
	r.protocol(RoleServiceProtocol)
	answer.ControlID = r.text("control_id", RoleServiceTextMaxBytes, true)
	if err := r.failed(); err != nil {
		return RoleControlAnswer{}, err
	}
	return answer, nil
}

// EncodeRoleControlAnswer encodes an answer that DecodeRoleControlAnswer takes back.
func EncodeRoleControlAnswer(answer RoleControlAnswer) ([]byte, error) {
	wire := map[string]any{
		"protocol":   RoleServiceProtocol,
		"control_id": answer.ControlID,
		"outcome":    answer.Outcome,
	}
	setRoleText(wire, "result", answer.Result)
	setRoleText(wire, "reason", answer.Reason)
	if answer.RetryAfterMS != 0 {
		wire["retry_after_ms"] = answer.RetryAfterMS
	}
	return encodeRoleRecord(wire, DecodeRoleControlAnswer, answer.ControlID, answer.Result, answer.Reason)
}

type roleControlOperation struct {
	kind         string
	generation   uint64
	role         string
	project      string
	operationID  string
	admissionKey string
	attemptID    string
	clears       string
}

func readRoleControlOperation(r *recordReader, fields, kinds []string, operands map[string][]string) roleControlOperation {
	var optional []string
	for _, kind := range kinds {
		optional = append(optional, operands[kind]...)
	}
	r.keys(fields, optional...)
	kind := r.word("kind", kinds)
	r.keys(slices.Concat(fields, operands[kind]))
	r.protocol(RoleServiceProtocol)
	operation := roleControlOperation{kind: kind, generation: r.integerWithin("generation", 1, JSONSequenceMax)}
	validID, length := isRandomID, randomIDHexLength
	if kind == RoleControlKindControl {
		validID, length = isDigestHex, digestHexLength
	}
	operation.operationID = r.matching("operation_id", validID, strconv.Itoa(length)+" lowercase hexadecimal characters")
	operation.role, operation.project = readExecuteRoleProject(r)
	if r.has("admission_key") {
		want := "adm." + strconv.FormatUint(operation.generation, 10) + "." + operation.operationID
		operation.admissionKey = r.matching("admission_key", func(value string) bool { return value == want }, "the admission key of its generation and operation")
	}
	if r.has("attempt_id") {
		operation.attemptID = r.text("attempt_id", RoleServiceTextMaxBytes, true)
	}
	if r.has("clears") {
		operation.clears = r.matching("clears", func(value string) bool {
			return isRandomID(value) || isDigestHex(value)
		}, "32 or 64 lowercase hexadecimal characters")
	}
	return operation
}

func (operation roleControlOperation) put(wire map[string]any) {
	wire["kind"] = operation.kind
	wire["generation"] = operation.generation
	wire["role"] = operation.role
	wire["project"] = operation.project
	wire["operation_id"] = operation.operationID
	setRoleText(wire, "admission_key", operation.admissionKey)
	setRoleText(wire, "attempt_id", operation.attemptID)
	setRoleText(wire, "clears", operation.clears)
}

func readRoleControlExecute(r *recordReader) RoleControlExecuteRequest {
	operation := readRoleControlOperation(r, roleControlExecuteFields, roleControlExecuteKinds, roleControlExecuteOperands)
	request := RoleControlExecuteRequest{
		Kind:         operation.kind,
		Generation:   operation.generation,
		Role:         operation.role,
		Project:      operation.project,
		OperationID:  operation.operationID,
		Deadline:     r.time("deadline"),
		AdmissionKey: operation.admissionKey,
		AttemptID:    operation.attemptID,
		Clears:       operation.clears,
	}
	if r.has("control_id") {
		request.ControlID = r.text("control_id", RoleServiceTextMaxBytes, true)
	}
	if r.has("command") {
		request.Command = r.text("command", RoleServiceRequestMaxBytes, true)
	}
	if r.has("activation_id") {
		request.ActivationID = r.matching("activation_id", isRandomID, "32 lowercase hexadecimal characters")
	}
	return request
}

// DecodeRoleExecuteMessage strictly decodes a message on RoleExecuteSubject. Its kind alone
// selects the arm, so a message that mixes the fields of two arms is refused.
func DecodeRoleExecuteMessage(raw []byte) (RoleExecuteMessage, error) {
	r := readRecord("role execute message", raw, RoleServiceRequestMaxBytes)
	var message RoleExecuteMessage
	if slices.Contains(roleActionKinds, r.word("kind", roleExecuteMessageKinds)) {
		message.Send = new(readRoleExecute(r))
	} else {
		message.Control = new(readRoleControlExecute(r))
	}
	if err := r.failed(); err != nil {
		return RoleExecuteMessage{}, err
	}
	return message, nil
}

// EncodeRoleExecuteMessage encodes the one arm that message sets, a SEND as
// EncodeRoleExecuteRequest does.
func EncodeRoleExecuteMessage(message RoleExecuteMessage) ([]byte, error) {
	if (message.Send == nil) == (message.Control == nil) {
		return nil, fmt.Errorf("native: role execute message: not exactly one arm")
	}
	if message.Send != nil {
		return EncodeRoleExecuteRequest(*message.Send)
	}
	request := message.Control
	wire := map[string]any{"protocol": RoleServiceProtocol, "deadline": canonicalTime(request.Deadline)}
	roleControlOperation{
		kind:         request.Kind,
		generation:   request.Generation,
		role:         request.Role,
		project:      request.Project,
		operationID:  request.OperationID,
		admissionKey: request.AdmissionKey,
		attemptID:    request.AttemptID,
		clears:       request.Clears,
	}.put(wire)
	setRoleText(wire, "control_id", request.ControlID)
	setRoleText(wire, "command", request.Command)
	setRoleText(wire, "activation_id", request.ActivationID)
	return encodeRoleRecord(wire, DecodeRoleExecuteMessage, request.ControlID, request.AttemptID, request.Command)
}

func readRoleExecutor(r *recordReader) RoleExecutorEndedRequest {
	return RoleExecutorEndedRequest{
		ExecutorAttempt: r.text("executor_attempt", RoleServiceTextMaxBytes, true),
		Instance:        r.text("instance", RoleServiceTextMaxBytes, true),
		Authority:       readRoleCompletionAuthority(r),
	}
}

func readRoleControlStart(r *recordReader) RoleControlStartRequest {
	operation := readRoleControlOperation(r, roleControlStartFields, roleControlOperationKinds, roleControlStartOperands)
	executor := readRoleExecutor(r)
	return RoleControlStartRequest{
		Generation:      operation.generation,
		Role:            operation.role,
		Project:         operation.project,
		Kind:            operation.kind,
		OperationID:     operation.operationID,
		ExecutorAttempt: executor.ExecutorAttempt,
		Instance:        executor.Instance,
		AdmissionKey:    operation.admissionKey,
		Clears:          operation.clears,
		Authority:       executor.Authority,
	}
}

func readRoleControlResult(r *recordReader) RoleControlResultRequest {
	operation := readRoleControlOperation(r, roleControlResultFields, roleControlOperationKinds, roleControlResultOperands)
	executor := readRoleExecutor(r)
	return RoleControlResultRequest{
		Generation:      operation.generation,
		Role:            operation.role,
		Project:         operation.project,
		Kind:            operation.kind,
		OperationID:     operation.operationID,
		ExecutorAttempt: executor.ExecutorAttempt,
		Instance:        executor.Instance,
		AdmissionKey:    operation.admissionKey,
		AttemptID:       operation.attemptID,
		Result:          r.text("result", RoleServiceAnswerMaxBytes, true),
		Authority:       executor.Authority,
	}
}

// DecodeRoleCompletionMessage strictly decodes a message on a listener's RoleCompletionSubject.
// Its callback alone selects the arm, and a message that states none is a SEND's completion.
func DecodeRoleCompletionMessage(raw []byte) (RoleCompletionMessage, error) {
	r := readRecord("role completion message", raw, RoleServiceRequestMaxBytes)
	var message RoleCompletionMessage
	if !r.has("callback") {
		message.Send = new(readRoleCompletion(r))
	} else {
		switch r.word("callback", roleCompletionCallbacks) {
		case RoleCompletionCallbackControlStart:
			message.ControlStart = new(readRoleControlStart(r))
		case RoleCompletionCallbackControlResult:
			message.ControlResult = new(readRoleControlResult(r))
		case RoleCompletionCallbackExecutorEnded:
			r.keys(roleExecutorFields)
			r.protocol(RoleServiceProtocol)
			message.ExecutorEnded = new(readRoleExecutor(r))
		}
	}
	if err := r.failed(); err != nil {
		return RoleCompletionMessage{}, err
	}
	return message, nil
}

func encodeRoleCallback(callback string, executor RoleExecutorEndedRequest, operation *roleControlOperation, result string) ([]byte, error) {
	authority, err := EncodeRoleRequestAuthority(executor.Authority)
	if err != nil {
		return nil, err
	}
	wire := map[string]any{
		"protocol":         RoleServiceProtocol,
		"callback":         callback,
		"executor_attempt": executor.ExecutorAttempt,
		"instance":         executor.Instance,
		"authority":        json.RawMessage(authority),
	}
	texts := []string{executor.ExecutorAttempt, executor.Instance, result}
	if operation != nil {
		operation.put(wire)
		texts = append(texts, operation.attemptID)
	}
	setRoleText(wire, "result", result)
	return encodeRoleRecord(wire, DecodeRoleCompletionMessage, texts...)
}

// EncodeRoleCompletionMessage encodes the one arm that message sets, a SEND's completion as
// EncodeRoleCompletionRequest does.
func EncodeRoleCompletionMessage(message RoleCompletionMessage) ([]byte, error) {
	arms := 0
	for _, set := range [...]bool{message.Send != nil, message.ControlStart != nil, message.ControlResult != nil, message.ExecutorEnded != nil} {
		if set {
			arms++
		}
	}
	if arms != 1 {
		return nil, fmt.Errorf("native: role completion message: not exactly one arm")
	}
	if message.Send != nil {
		return EncodeRoleCompletionRequest(*message.Send)
	}
	if request := message.ControlStart; request != nil {
		return encodeRoleCallback(RoleCompletionCallbackControlStart, RoleExecutorEndedRequest{
			ExecutorAttempt: request.ExecutorAttempt,
			Instance:        request.Instance,
			Authority:       request.Authority,
		}, &roleControlOperation{
			kind:         request.Kind,
			generation:   request.Generation,
			role:         request.Role,
			project:      request.Project,
			operationID:  request.OperationID,
			admissionKey: request.AdmissionKey,
			clears:       request.Clears,
		}, "")
	}
	if request := message.ControlResult; request != nil {
		return encodeRoleCallback(RoleCompletionCallbackControlResult, RoleExecutorEndedRequest{
			ExecutorAttempt: request.ExecutorAttempt,
			Instance:        request.Instance,
			Authority:       request.Authority,
		}, &roleControlOperation{
			kind:         request.Kind,
			generation:   request.Generation,
			role:         request.Role,
			project:      request.Project,
			operationID:  request.OperationID,
			admissionKey: request.AdmissionKey,
			attemptID:    request.AttemptID,
		}, request.Result)
	}
	return encodeRoleCallback(RoleCompletionCallbackExecutorEnded, *message.ExecutorEnded, nil, "")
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
