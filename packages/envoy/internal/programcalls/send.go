package programcalls

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/roleholder"
)

const (
	listenerLanePrefix = bus.NotificationTopicPrefix + "envoy."
	callerTextBytes    = 256
	daemonKeepWindow   = roleholder.KeptRoleWindow
)

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// dispatchFieldRefusal says why the caller may not send field, which only Dispatch may, or is empty.
func (c *call) dispatchFieldRefusal(field string) string {
	switch {
	case c.dispatchPrincipal == "":
		return field + " is taken from Dispatch's own principal alone, and this listener names none (" + dispatchPrincipalEnvVar + ")"
	case c.isDispatch(c.caller):
		return ""
	case c.caller.Principal == "":
		return field + " is taken from Dispatch's own principal alone, and this request's credential proves no principal"
	}
	return fmt.Sprintf("%s is taken from Dispatch's own principal alone, and this request's credential proves %s", field, c.caller.Principal)
}

// boundTo refuses a broker token that acts as another session than its own.
func (c *call) boundTo(sessionID, path string) error {
	if !c.caller.Broker || sessionID == "" || c.caller.Token.Session == sessionID {
		return nil
	}
	shownPath, _ := credentialform.MaskCut(path, callerTextBytes)
	c.logger.Warn("listener: broker token acts as another session",
		slog.String("token_session", c.caller.Token.Session), slog.String("request_session", sessionID), slog.String("path", shownPath))
	return forbidden(fmt.Sprintf("this access token acts as session %s, so it may not act as %s", c.caller.Token.Session, sessionID), "source_session")
}

// keepForRefusal judges keep_for, which Dispatch and a Legion daemon alone may send, and only for a role.
func (c *call) keepForRefusal(raw, role string) error {
	const field = "keep_for"
	if raw == "" {
		return nil
	}
	most := bus.KeptRoleWindowMax
	if no := c.dispatchFieldRefusal(field); no != "" {
		if !c.caller.Daemon {
			return forbidden(no+"; a Legion daemon's own broker token may send it too, and this request's credential is not one", field)
		}
		most = daemonKeepWindow
	}
	if role == "" {
		return invalid(field+" requires a role publish or a role-marked send", field)
	}
	if c.caller.Daemon {
		claim, err := contracts.RoleClaimOf(role)
		if err != nil || !slices.Contains(c.caller.Token.Projects, claim.Project) {
			return forbidden(fmt.Sprintf("%s is taken from a Legion daemon's token for a role of its own project, %s, alone, and role %s is not one",
				field, strings.Join(c.caller.Token.Projects, ", "), role), field)
		}
	}
	if keep, ok := bus.ParseKeepFor(raw); !ok || keep > most {
		return invalid(fmt.Sprintf("%s must be a Go duration in whole minutes from %s to %s", field, time.Minute, most), field)
	}
	return nil
}

func publisherSourceRefusal(source string) error {
	source = strings.TrimSpace(source)
	if publisher, ok := contracts.PublisherOf(source); ok {
		return invalid("source "+source+" is refused: only "+publisher+" writes it, and a session reads a message under it as that publisher's own; name source agent, or none", "source")
	}
	return nil
}

func namesPublisher(sessionID string) bool {
	sessionID = strings.TrimFunc(sessionID, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
	return slices.ContainsFunc(listenerwire.EnvelopeSources(), func(source string) bool { return strings.EqualFold(source, sessionID) })
}

func sourceUnjudged(subject string) bool {
	if _, lane := bus.ControllerNoticeRole(subject); lane {
		return false
	}
	return strings.HasPrefix(subject, contracts.LegionNoticeTopicPrefix) || strings.HasPrefix(subject, bus.ExceptionTopicPrefix)
}

func (f *Front) sourceRefusal(source, sourceSession, subject string) error {
	switch {
	case !f.client.SourceCheckEnabled() || strings.HasPrefix(subject, native.ProgramTopicPrefix):
		return nil
	case strings.TrimSpace(source) == "envoy":
		return invalid("source envoy is refused: only Envoy writes it; name source agent, or none", "source")
	case sourceUnjudged(subject):
		return nil
	case namesPublisher(sourceSession):
		return invalid(fmt.Sprintf("source_session %.100q is a publisher's name; name a session's id, or leave source_session out", sourceSession), "source_session")
	case !native.PublisherSourceAllowed(source, subject):
		return invalid(fmt.Sprintf("source %.100q is refused on %q; name source agent, or none", source, subject), "source")
	}
	return nil
}

func isAlias(address string) bool { return strings.HasPrefix(address, contracts.TaskSubagentPrefix) }

// directSend is one message to one session. sender and recipient are the sessions that own the two
// addresses, which are the addresses themselves but for a task subagent.
type directSend struct {
	*call
	rec     *record
	request listenerwire.SendRequest

	source, target           string
	sender, recipient        string
	aliasSource, aliasTarget bool

	item           contracts.Envelope
	subject, msgID string
	keyed          bool
}

func (f *Front) serveSend(w http.ResponseWriter, r *http.Request) {
	c := f.newCall(r)
	s := &directSend{call: c, rec: f.newRecord(w, r, c.caller, sendRoute)}
	if r.Method != http.MethodPost {
		s.rec.fail(refusal(http.StatusMethodNotAllowed, outcomeInvalidRequest, "method not allowed"))
		return
	}
	ctx, cancel := clock.WithShownTimeout(f.clock, r.Context(), requestBudget)
	defer cancel()
	if err := readBody(w, r, &s.request); err != nil {
		s.rec.fail(err)
		return
	}
	if err := s.check(r); err != nil {
		s.rec.fail(err)
		return
	}
	charge, err := f.senders.admit(c.caller, s.item, s.sender)
	if err != nil {
		s.rec.fail(err)
		return
	}
	s.rec.charge = charge
	defer charge.settle()
	answer, err := s.deliver(ctx, c.senderOf(r, s.item))
	if err != nil {
		s.rec.fail(err)
		return
	}
	s.rec.accept(http.StatusOK, answer)
}

// check refuses a send for what the request itself says, before anything is read or counted.
func (s *directSend) check(r *http.Request) error {
	request := &s.request
	s.source, s.target = strings.TrimSpace(request.SourceSession), strings.TrimSpace(request.TargetSession)
	s.sender, s.recipient = s.source, s.target
	s.aliasSource, s.aliasTarget = isAlias(s.source), isAlias(s.target)
	s.rec.lane, s.rec.role, s.rec.source, s.rec.sourceSession = s.target, request.Role, request.Source, request.SourceSession
	if err := s.projectRefusal(); err != nil {
		return err
	}
	if contracts.TakeoverTarget(s.target) {
		return invalid("target_session is reserved for the listener's takeover copies", "target_session")
	}
	if err := s.readAliases(); err != nil {
		return err
	}
	if err := s.boundTo(s.sender, r.URL.Path); err != nil {
		return err
	}
	if err := s.keepForRefusal(request.KeepFor, request.Role); err != nil {
		return err
	}
	if err := s.roleMarkRefusal(); err != nil {
		return err
	}
	switch {
	case s.target == "":
		return invalid("target_session is required", "target_session")
	case !natsgrant.SessionToken(s.target):
		return invalid("target_session must be valid UTF-8 and contain no dots, wildcards (* or >), whitespace, or control characters", "target_session")
	case strings.TrimSpace(request.Message) == "":
		return invalid("message is required", "message")
	}
	message, err := readMessageBody(request.MessageBody)
	if err != nil {
		return err
	}
	s.item = contracts.AgentSendEnvelope(s.target, request.IdempotencyKey, message)
	s.place()
	s.rec.item = &s.item
	return s.itemRefusal()
}

func (s *directSend) projectRefusal() error {
	const field = "project"
	project := s.request.Project
	if project == "" {
		return nil
	}
	if no := s.dispatchFieldRefusal(field); no != "" {
		return invalid(no, field)
	}
	if s.request.Source != "dispatch" {
		return invalid(field+" is taken only on a send whose source is dispatch", field)
	}
	if project != contracts.NoProject && !projectKey.MatchString(project) {
		return invalid(fmt.Sprintf("%s %.100q is neither %s, for no project, nor a project key: %s", field, project, contracts.NoProject, contracts.ProjectKeyRule), field)
	}
	return nil
}

func (s *directSend) readAliases() error {
	if !s.aliasSource && !s.aliasTarget {
		return nil
	}
	request := &s.request
	if request.Source != "" && request.Source != "agent" || request.Role != "" || request.KeepFor != "" || request.Handoff != nil && *request.Handoff {
		return forbidden("task subagent addresses are only for plain direct agent messages")
	}
	if s.aliasSource {
		owner, ok := contracts.TaskSubagentOwner(s.source)
		if !ok {
			return invalid("invalid task subagent address", "source_session")
		}
		s.sender, request.SourceSession = owner, s.source
	}
	if s.aliasTarget {
		owner, ok := contracts.TaskSubagentOwner(s.target)
		if !ok {
			return invalid("invalid task subagent address", "target_session")
		}
		s.recipient = owner
	}
	return nil
}

func (s *directSend) roleMarkRefusal() error {
	role := s.request.Role
	if role == "" {
		return nil
	}
	if no := s.dispatchFieldRefusal("role"); no != "" {
		return forbidden(no, "role")
	}
	if !roles.Valid(role) {
		return invalid(fmt.Sprintf("role %q is no role a claim can name", role), "role")
	}
	return s.roles.throughListener(role)
}

func (s *directSend) place() {
	agent := contracts.LegacyAgentSubject(s.target)
	s.keyed = s.request.IdempotencyKey != ""
	s.subject, s.msgID = agent, bus.StoredMsgID(s.item)
	if s.keyed {
		s.msgID = bus.KeyedMsgID(s.item, agent)
	}
	subject, topic, err := contracts.DispatchSessionCopyNames(s.request.Project, s.target)
	if err != nil {
		s.logger.Warn("listener send stays on the session's agent subject: Dispatch's form cannot name the session",
			slog.String("session_id", s.target), slog.String("event_id", s.item.EventID), slog.String("error", err.Error()))
		return
	}
	s.subject, s.item.Topic = subject, topic
}

func (s *directSend) itemRefusal() error {
	fromDispatch := s.item.Source == "dispatch"
	var ofCaller error
	if s.aliasSource || s.aliasTarget {
		if mode, err := native.DeliveryMode(s.item.Payload); mode != "" || err != nil {
			ofCaller = forbidden("task subagent addresses cannot carry a targeted delivery mode", "payload")
		}
	}
	if fromDispatch {
		if no := s.dispatchFieldRefusal("source"); no != "" {
			ofCaller = forbidden(no, "source")
		}
	}
	if !fromDispatch || ofCaller == nil {
		if err := s.sourceRefusal(s.item.Source, s.item.SourceSession, s.subject); err != nil {
			return err
		}
	}
	if err := s.item.ValidateSend(); err != nil {
		return invalid(err.Error())
	}
	if ofCaller != nil {
		return ofCaller
	}
	if !fromDispatch {
		if err := publisherSourceRefusal(s.item.Source); err != nil {
			return err
		}
	}
	return s.tooLarge(s.item, s.msgID)
}

func (s *directSend) deliver(ctx context.Context, sender requestSender) (listenerwire.SendResponse, error) {
	if s.aliasSource {
		named, err := s.namesAlias(ctx, s.sender, s.source)
		if err != nil {
			return listenerwire.SendResponse{}, err
		}
		if !named {
			return listenerwire.SendResponse{}, forbidden("the parent has not registered this task subagent address", "source_session")
		}
		sender.tokenSession = s.source
	}
	last, err := s.listOf(ctx, s.recipient)
	if err != nil {
		return listenerwire.SendResponse{}, err
	}
	hidden, err := s.hold.over(s.recipient).hides(last.rights())
	if err != nil {
		return listenerwire.SendResponse{}, err
	}
	if s.aliasTarget && !hidden {
		named, err := s.namesAlias(ctx, s.recipient, s.target)
		if err != nil {
			return listenerwire.SendResponse{}, err
		}
		hidden = !named
	}
	if hidden || !native.ValidNativeSessionID(s.recipient) {
		return listenerwire.SendResponse{}, unknownSession(s.target)
	}
	stamped := make(chan *contracts.EnvelopeSender, 1)
	go func() { stamped <- s.stamp(ctx, s.sender, last.rights().projects) }()
	var repeat *keyedRepeat
	if s.keyed {
		if repeat, err = s.repeatOf(ctx, s.item, s.target, s.msgID); err != nil {
			return listenerwire.SendResponse{}, err
		}
	}
	found := s.recipientOf(ctx, s.recipient, last)
	duplicate := false
	switch {
	case repeat != nil && repeat.unread != nil:
		return listenerwire.SendResponse{}, repeat.unread
	case repeat != nil:
		duplicate = s.answerStored(ctx, s.rec, sender, &s.item, repeat.held)
	default:
		if err := s.recipientRefusal(found); err != nil {
			return listenerwire.SendResponse{}, err
		}
		s.item.Sender = <-stamped
		if err := s.finishedBodyTooLarge(s.item); err != nil {
			return listenerwire.SendResponse{}, err
		}
		if err := s.stoppedRefusal(found); err != nil {
			return listenerwire.SendResponse{}, err
		}
		item := s.item
		duplicate, err = s.store(ctx, s.rec, sender, &s.item, func() (bus.StoredAck, error) {
			return s.client.PublishAckAsKeptFor(ctx, s.subject, item, s.msgID, bus.KeepFor(0, item.DedupeKey))
		}, func(seq uint64) (contracts.Envelope, error) { return s.keyedCopy(ctx, s.target, item.DedupeKey, seq) })
		if err != nil {
			return listenerwire.SendResponse{}, err
		}
	}
	answer := listenerwire.SendResponse{
		Envelope: s.shownEnvelope(ctx, s.item), ExpectsReply: expectsReplyAnswer(s.request.ExpectsReply, s.item.ExpectsReply),
		Recipient: s.target, RecipientState: listenerwire.SessionGone, State: listenerwire.SendStopped,
		LastSeen: found.lastSeen, Duplicate: duplicate,
	}
	if found.runs() {
		answer.RecipientState, answer.State = listenerwire.SessionLive, listenerwire.SendConnected
	}
	return answer, nil
}

// recipientRefusal is why nothing is stored for the recipient: nobody knows the session, its mail goes
// another way, no login of it gives it a post of Dispatch's, or it does not take the delivery mode.
func (s *directSend) recipientRefusal(found recipient) error {
	switch {
	case found.last == nil && found.state == listenerwire.SessionGone && found.unknown != nil:
		return found.unknown
	case found.last == nil && found.state == listenerwire.SessionGone, found.last != nil && found.last.Kind() == listentry.MoveEnd:
		return unknownSession(s.target)
	}
	if s.withholdsPost(found.last) {
		return forbidden(listenerwire.NoLoginForPost)
	}
	mode, err := native.DeliveryMode(s.item.Payload)
	if err != nil {
		return forbidden(fmt.Sprintf("session %s sent a delivery mode that cannot be read unambiguously", s.target))
	}
	if mode != "" && len(found.capabilities) > 0 && !slices.Contains(found.capabilities, mode) {
		return forbidden(fmt.Sprintf("session %s does not advertise %s", s.target, mode))
	}
	return nil
}

func (s *directSend) stoppedRefusal(found recipient) error {
	if !s.request.ConnectedOnly && !s.aliasTarget || found.runs() {
		return nil
	}
	if found.unknown != nil {
		return found.unknown
	}
	return refusal(http.StatusConflict, outcomeSessionStopped, "the session is stopped")
}

func (s *directSend) withholdsPost(last *listEntry) bool {
	if s.item.Source != "dispatch" || last == nil || last.List.Handover != nil {
		return false
	}
	body, err := json.Marshal(s.item)
	if err != nil {
		return false
	}
	frame, why := copyrules.ReadStoredFrame(s.subject, body)
	if why != "" {
		return false
	}
	copied := visible.CopyOf(frame, s.subject)
	copied.ProjectsKnown = true
	verdict := visible.Judge(visible.Reader{
		Session: s.recipient, Projects: last.scope.Projects, TokenProjects: last.scope.Projects,
		RightsKnown: true, Member: visible.FullMember, ScopeOpensMail: true,
	}, s.private(), copied)
	return verdict.Answer == visible.Withheld && verdict.Err == nil
}
