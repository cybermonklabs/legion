package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const unreadDeliverySight = "could not read the receiving registration's access"

var errUnreadRecipient = errorf(apicode.EnvoyUnavailable, unreadDeliverySight)

var errUnprovenSession = errors.New("only an edge listener has reported this session, and no broker credential has proven it yet")

var errNoRegistrationClient = errors.New("no Envoy listener is configured, so no receiving registration can be read")

const unprovenSessionProcedure = "docs/site/src/content/docs/dispatch/server/project-ownership.md#a-session-that-only-an-edge-listener-has-reported"

type recipientCheckKey struct{}

// recipientCheck is the receiving credential of each target, and none for a target that names no session which the
// writer sees.
type recipientCheck map[string]model.Actor

func (s *server) receivingActor(ctx context.Context, sessionID string) (model.Actor, error) {
	actor, _, err := s.receivingRegistration(ctx, sessionID)
	return actor, err
}

func (s *server) receivingRegistration(ctx context.Context, sessionID string) (actor model.Actor, registered bool, err error) {
	unknown := model.Actor{Kind: "session", ID: sessionID}
	if sessionID == "" {
		return unknown, false, nil
	}
	if s.deps.Envoy == nil {
		return unknown, false, errNoRegistrationClient
	}
	registration, err := s.deps.Envoy.SessionAccess(ctx, sessionID)
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		return unknown, false, nil
	}
	if err != nil {
		return unknown, false, err
	}
	credential := registration.Credential
	if credential == nil {
		return unknown, true, nil
	}
	return access.RecipientActor(sessionID, credential.Person, credential.Projects, credential.Broker, credential.HeldTo), true, nil
}

// callerSeesSession is whether the caller sees the session. It answers errUnreadRecipient for one that the caller sees
// and that only an edge listener has reported: a message to it would be stored without a project, and the session's
// credential could never read it. A caller who does not see the session learns nothing of that.
func (s *server) callerSeesSession(ctx context.Context, sessionID string) (visible bool, err error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return false, err
	}
	var unproven bool
	err = s.deps.Store.Pool.QueryRow(ctx, `select `+access.SessionClause("$1::text", "$2")+`,
		exists (select from public.agent_sessions held where held.id = $1::text and held.placed_by_edge)`,
		sessionID, access.VisibilityArgument(viewer)).Scan(&visible, &unproven)
	if err == nil && visible && unproven {
		return false, s.refuseUnreadRecipient("session:"+sessionID, sessionID, errUnprovenSession, "procedure", unprovenSessionProcedure)
	}
	return visible, err
}

// recipientAccessRequired is access.RecipientAccessRequired without its read while nothing is restricted.
func (s *server) recipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	if s.nothingRestricted() {
		return false, nil
	}
	return access.RecipientAccessRequired(ctx, q)
}

// prepareRecipientCheck reads the receiving credential of each target, and refuses the write while one is unread. An
// unread credential of added, the sessions that the write may make followers, refuses only a write that adds them
// (refuseStoredRecipients).
func (s *server) prepareRecipientCheck(ctx context.Context, targets []string, added ...string) (context.Context, error) {
	if len(targets)+len(added) == 0 {
		return ctx, nil
	}
	required, err := s.recipientAccessRequired(ctx, s.deps.Store.Pool)
	if err != nil || !required {
		return ctx, err
	}
	prepared := make(recipientCheck, len(targets)+len(added))
	if prior, ok := ctx.Value(recipientCheckKey{}).(recipientCheck); ok {
		maps.Copy(prepared, prior)
	}
	for index, target := range slices.Concat(targets, added) {
		if _, held := prepared[target]; held {
			continue
		}
		recipient, err := s.prepareRecipient(ctx, target)
		if index >= len(targets) && errors.Is(err, errUnreadRecipient) {
			continue
		}
		if err != nil {
			return ctx, err
		}
		prepared[target] = recipient
	}
	return context.WithValue(ctx, recipientCheckKey{}, prepared), nil
}

func (s *server) prepareRecipient(ctx context.Context, target string) (model.Actor, error) {
	sessionID, literalSession := strings.CutPrefix(target, "session:")
	if !literalSession || !native.ValidSubjectToken(sessionID) {
		route, err := model.ParseRoute(target)
		if err != nil {
			return model.Actor{}, err
		}
		if route.Kind == "role" {
			return s.prepareRoleHolder(ctx, target, route.ID)
		}
		sessionID = route.ID
	}
	unknown := model.Actor{Kind: "session", ID: sessionID}
	if sessionID == "" {
		return unknown, nil
	}
	// A hidden session's registration is read too: a failed read refuses an absent id, so it refuses a hidden one.
	actor, err := s.receivingActor(ctx, sessionID)
	if err != nil {
		return model.Actor{}, s.refuseUnreadRecipient(target, sessionID, err)
	}
	visible, err := s.callerSeesSession(ctx, sessionID)
	if err != nil || !visible {
		return unknown, err
	}
	return actor, nil
}

func (s *server) prepareRoleHolder(ctx context.Context, target, role string) (model.Actor, error) {
	vacant := model.Actor{Kind: "session"}
	if _, err := s.requestViewer(ctx); err != nil {
		return vacant, err
	}
	if project := contracts.RoleProject(role); project != contracts.NoProject && !projectSeen(ctx)(project) {
		return vacant, nil
	}
	holder := s.resolveMentionTarget(ctx, target, "btw").attemptSessionID
	if holder == "" {
		return vacant, nil
	}
	visible, err := s.callerSeesSession(ctx, holder)
	if err != nil || !visible {
		return vacant, err
	}
	actor, err := s.receivingActor(ctx, holder)
	if err != nil {
		return model.Actor{}, s.refuseUnreadRecipient(target, holder, err)
	}
	return actor, nil
}

// receivingSessionReads reports whether the credential that sessionID is registered under reads the stored row, and,
// where target names that session, whether the row's writer sees it. It is for text that Dispatch itself sends to a
// session, whose sender has no access of its own to judge by, and for a session that answers a row before its delivery
// is recorded as sent.
func (s *server) receivingSessionReads(ctx context.Context, sessionID, table, id, target string) (bool, error) {
	required, err := s.recipientAccessRequired(ctx, s.deps.System.Pool)
	if err != nil || !required {
		return err == nil, err
	}
	actor, err := s.receivingActor(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return access.RecipientMayReadStored(ctx, s.deps.System.Pool, actor, table, id, target)
}

const answerUnheard = "The sender does not get this answer, because this session has used a project that the sender may not see. A new session can answer."

// answerNotice is what the stored answer to a post says of the post's sender: they may read the post and not the answer.
// It says nothing where Dispatch could not judge the sender, since the answer is stored in any case.
func (s *server) answerNotice(ctx context.Context, table string, sender model.Actor, post, answer string) string {
	unheard, err := s.senderMissesAnswer(ctx, table, sender, post, answer)
	if err != nil && !errors.Is(err, envoybus.ErrItemUndecided) {
		s.log().Warn("dispatch: could not tell whether the sender of a post gets its answer", "table", table, "post", post, "answer", answer, "error", err)
	}
	if err != nil || !unheard {
		return ""
	}
	return answerUnheard
}

func (s *server) senderMissesAnswer(ctx context.Context, table string, sender model.Actor, post, answer string) (bool, error) {
	required, err := s.recipientAccessRequired(ctx, s.deps.System.Pool)
	if err != nil || !required {
		return false, err
	}
	credential, session := model.BrowserActor(sender.ID), ""
	if sender.Kind == "session" {
		session = sender.ID
	} else if sender.Act != nil && sender.Act.SessionProven {
		session = sender.Act.Session
	}
	if session != "" {
		if credential, err = s.receivingActor(ctx, session); err != nil {
			return false, err
		}
	}
	reads, err := access.RecipientMayReadStored(ctx, s.deps.System.Pool, credential, table, post, "")
	if err != nil || !reads {
		return false, err
	}
	reads, err = access.RecipientMayReadStored(ctx, s.deps.System.Pool, credential, table, answer, "")
	return err == nil && !reads, err
}

func (s *server) refuseUnreadRecipient(target, sessionID string, err error, more ...any) error {
	s.log().Warn("dispatch: could not read a receiving registration before a write",
		append([]any{"target", target, "session", sessionID, "error", err}, more...)...)
	return errUnreadRecipient
}

func (s *server) prepareRecipientRequest(w http.ResponseWriter, r *http.Request, targets []string, added ...string) (*http.Request, bool) {
	ctx, err := s.prepareRecipientCheck(r.Context(), targets, added...)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return r, false
	}
	return r.WithContext(ctx), true
}

func (s *server) refuseStoredRecipients(ctx context.Context, q store.Queryer, table, id string, targets []string, action string) error {
	if len(targets) == 0 {
		return nil
	}
	required, err := s.recipientAccessRequired(ctx, q)
	if err != nil || !required {
		return err
	}
	scoped, err := access.RecipientStoredHasProject(ctx, q, table, id)
	if err != nil || !scoped {
		return err
	}
	prepared, _ := ctx.Value(recipientCheckKey{}).(recipientCheck)
	for _, target := range targets {
		actor, held := prepared[target]
		if !held {
			return errUnreadRecipient
		}
		if actor.Credential == nil {
			continue
		}
		allowed, err := access.RecipientMayReadStored(ctx, q, actor, table, id, "")
		if errors.Is(err, envoybus.ErrItemUndecided) {
			continue
		}
		if err != nil {
			return err
		}
		if !allowed {
			noteRefusalItem(ctx, refusalItem{Table: "agent_sessions", ID: actor.ID})
			return errorf(apicode.SessionOutsideProject, "session %s cannot %s", actor.ID, action)
		}
	}
	return nil
}

// refuseOutsidersNamed refuses an answer whose text names a session that may not read the question. A session that
// the writer may not see refuses nothing, as one that does not exist, and neither does an unread registration: the
// outbox judges the session's copy again at each try.
func (s *server) refuseOutsidersNamed(ctx context.Context, askID string, targets []string) error {
	if len(targets) == 0 {
		return nil
	}
	required, err := s.recipientAccessRequired(ctx, s.deps.Store.Pool)
	if err != nil || !required {
		return err
	}
	prepared := recipientCheck{}
	var read []string
	for _, target := range targets {
		sessionID, session := strings.CutPrefix(target, "session:")
		if !session {
			continue
		}
		visible, err := s.callerSeesSession(ctx, sessionID)
		if errors.Is(err, errUnreadRecipient) {
			continue
		}
		if err != nil {
			return err
		}
		if !visible {
			continue
		}
		actor, err := s.receivingActor(ctx, sessionID)
		if err != nil {
			s.log().Warn("dispatch: could not read the registration of a session that an answer names",
				"ask", askID, "session", sessionID, "error", err)
			continue
		}
		prepared[target], read = actor, append(read, target)
	}
	return s.refuseStoredRecipients(context.WithValue(ctx, recipientCheckKey{}, prepared), s.deps.Store.Pool,
		"asks", askID, read, "read this question")
}

func sessionTarget(actor model.Actor) []string {
	if actor.Kind != "session" || actor.ID == "" {
		return nil
	}
	return []string{"session:" + actor.ID}
}

func postRecipientTable(post listenerwire.DispatchPost) (string, error) {
	switch post.Kind {
	case listenerwire.DispatchPostComment:
		return "comments", nil
	case listenerwire.DispatchPostMessage:
		return "messages", nil
	default:
		return "", fmt.Errorf("unknown Dispatch post kind %q", post.Kind)
	}
}

func (s *server) postRecipientAccess(ctx context.Context, post listenerwire.DispatchPost, target, sessionID string) (bool, error) {
	system := s.deps.System
	if system == nil || system.Pool == nil {
		return false, errors.New("recipient authorization requires a system store")
	}
	q := system.Pool
	required, err := s.recipientAccessRequired(ctx, q)
	if err != nil || !required {
		return !required && err == nil, err
	}
	table, err := postRecipientTable(post)
	if err != nil {
		return false, err
	}
	actor, registered, err := s.receivingRegistration(ctx, sessionID)
	if err != nil {
		return false, err
	}
	// The listener keeps this copy or hands it to a daemon, and judges its receiver before either.
	if !registered {
		return access.WriterSeesSession(ctx, q, table, post.ID, target, sessionID)
	}
	return access.RecipientMayReadStored(ctx, q, actor, table, post.ID, target)
}

// unseenTarget answers a post for a target that its writer may not see as the listener answers one that does not
// exist, and asks it nothing.
func unseenTarget(target, delivery string) ResolvedMention {
	if role := routeRole(target); role != "" {
		return resolvedMention(target, delivery, vacantRole(role))
	}
	return resolvedMention(target, delivery, unknownSessionTarget(strings.TrimPrefix(target, "session:"), dispatchenvoy.ErrNotFound))
}

func (s *server) logUnseenTarget(post listenerwire.DispatchPost, target string, attempt int) {
	s.log().Info("dispatch: a post does not reach what it is addressed to",
		"post_kind", post.Kind, "post", post.ID, "target", target, "attempt", attempt, "reason", "its writer may not see it")
}

func (s *server) postRecipientFailure(ctx context.Context, post listenerwire.DispatchPost, target, sessionID string) string {
	allowed, err := s.postRecipientAccess(ctx, post, target, sessionID)
	if err != nil {
		return s.unreadRecipientFailure(post, sessionID, err)
	}
	if !allowed {
		return contracts.NoLiveSession + " " + sessionID
	}
	return ""
}

func (s *server) unreadRecipientFailure(post listenerwire.DispatchPost, sessionID string, err error) string {
	s.log().Warn("dispatch: could not read a receiving registration before a send",
		"post_kind", post.Kind, "post", post.ID, "session", sessionID, "error", err)
	return unreadDeliverySight
}
