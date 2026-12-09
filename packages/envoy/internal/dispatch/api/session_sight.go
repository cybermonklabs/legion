package api

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// session_sight.go holds the api's half of a session's sight (access.SessionSeesProjectClause):
// Dispatch gives no session work of a project that session does not see, and sends it none of
// that project's items. The outbox applies the same rule to every copy of an event it publishes
// to a session, and records nothing for a copy it withholds.
//
// What a writer asks for, the api refuses before it writes or sends anything, 403
// SESSION_OUTSIDE_PROJECT (sightRefusal), so the writer sees why and nothing of the write is
// stored: a session route set on an issue (writeIssue, both versions' PATCH), a session added to
// an ask's followers (writeAskFollower, both versions' follow), a claim made in a session's name
// (claimIssueAs, both versions' claim), a comment's mention of a session, or of a role whose holder
// the mention resolves to a session, on an issue or a document (writeComment), a targeted issue
// message to a session, to a role whose holder is a session, or a person's reply that inherits
// its thread's session target (createStoredMessage). Every such write is on an issue, an ask or a
// document the writer reads, read as the writer reads it (projectSeenByWriter,
// askProjectSeenByWriter), so the refusal names a project the writer sees, and the session it
// names is the one the writer named. It refuses only a session the writer sees
// (access.SessionClause, refusalOfSeenSession): a refusal of one the writer cannot see would show
// the writer that the session exists, so such a write is refused nothing and made, and its copies
// are judged when they are sent, as below.
//
// A Rewrite's side question to the session that asked (askRewriteSideQuestion) is the server's
// own write. It reads the ask's project on the system pool (readAskProject), with no viewer.
// Dispatch sees every session, so its recipient-admission refusal stands (refusalOfSeenSession):
// nothing is stored or sent, and the Rewrite runs without the question.
//
// The session's sight is the session's, never the writer's: it is read as the server, on the
// system store before the write's transaction opens (readSight), or as the owner inside it where
// the session is known only there, as a reply's inherited target is (refuseSessionOutsideProjectIn).
// A verdict that rests on a listener list of a stored listener record that has expired
// (access.SightListUnread) has the record refreshed first, never inside a transaction, and is
// read again; one that still rests on an expired list is refused 503 ENVOY_UNAVAILABLE, with
// nothing written. With no listener configured, which lists nothing, the record is judged as it
// stands (readSightOn).
//
// What no writer asks for at the moment of the send - a mention's or a message's send made after
// its write, by its sender's lane, a Retry or the delivery sweep, a role whose holder the send's
// resolution names (a reply that takes its thread's role target, a message to a role no session
// held when it was written), a session the writer could not see, or a copy Dispatch queues for a
// session the listener does not know - is judged again at the send itself (withheldFromDelivery,
// withheldFromSession): such a session is sent nothing, and the attempt settles failed with why,
// which is what its card shows the person who wrote it. A sight Dispatch could not judge sends
// nothing on that read and is tried again.
//
// A write or a delivery of no project - a direct message, a file of an agent's conversation - is
// judged by nothing here. With no private project and no limited member every session sees every
// project, so nothing depends on a list, nothing is refreshed, and nothing is refused or withheld.

// sightUnreadPrefix begins the failure a delivery records when Dispatch could not read whether its
// session sees the delivery's project (withheldFromSession), or could not judge what the session
// may learn of from its frame (frameUnreadFailure), as when its database failed for a moment:
// nothing was sent, and the next try reads the sight again, so retryableDeliveryFailure retries
// it.
const sightUnreadPrefix = "sight unread: "

// sessionOutsideProjectRefusal is the refusal a /api/v2 row declares where its write judges a
// session's sight (sightRefusal); envoyUnreachableRefusal is the one of a verdict that still
// depends on an expired listener list.
var sessionOutsideProjectRefusal = apicode.Refusal{Condition: apicode.SessionCannotSeeProject, Code: apicode.SessionOutsideProject}

// sessionSightDescription is the sentence a route's description says of its refusal of a write that
// gives a session work or an item of a project it does not see (sightRefusal): subject names what
// the write asks of a session, and owner whose project the session must see.
func sessionSightDescription(subject, owner string) string {
	return subject + " that does not see " + owner + " project is 403 SESSION_OUTSIDE_PROJECT, naming the session and the " +
		"project, and 503 ENVOY_UNAVAILABLE where that verdict rests on the session's token list and the listener does " +
		"not answer a read of it; either writes and sends nothing."
}

// sessionOutsideProjectText is SESSION_OUTSIDE_PROJECT's message; its format arguments are, in
// order, the session, the project, what the write asked of the session, and the project twice more.
const sessionOutsideProjectText = "session %s cannot see project %s, so it cannot %s: " +
	"every person the session acts for must see %s, and while %s is private the session's token list " +
	"must name it: the list its listener records for it, else the list of the broker-issued token " +
	"it presented that expires last; a session with neither list sees only the public projects"

// sessionSightListExpiredText is the message of sightRefusal's 503 ENVOY_UNAVAILABLE, with the
// session and the project: the listener did not answer, so nothing was written.
const sessionSightListExpiredText = "the Envoy listener did not answer Dispatch's read of its sessions, so Dispatch cannot tell " +
	"whether session %s may see project %s; nothing was written: try again"

// sightPool is the pool a session's sight and a delivery's project are read on: the system
// store's, so neither the writer's nor the sender's viewer narrows what the server judges by. A
// server with no system store has no database to read them from.
func (s *server) sightPool() (*store.Pool, error) {
	if system := s.deps.System; system != nil && system.Pool != nil {
		return system.Pool, nil
	}
	return nil, errorf(apicode.DatabaseUnavailable, "database unavailable")
}

// projectOf is the project of an issue, else of a document (graphstore.ScopeOf), read through q,
// and "" for neither, for a row q does not read, and for a file of an agent's conversation, which
// belongs to no project.
func projectOf(ctx context.Context, q graphstore.Queryer, issueKey, artifactID *string) (string, error) {
	if issueKey == nil && artifactID == nil {
		return "", nil
	}
	project, _, err := graphstore.ScopeOf(ctx, q, issueKey, artifactID)
	return project, err
}

// projectSeenByWriter is the project of an issue, else of a document, as the request's writer
// reads it, under its viewer's row security: an issue or a document the writer does not see has
// no row and answers "", and the write that asks answers it as it answers one nobody holds,
// before it writes anything.
func (s *server) projectSeenByWriter(ctx context.Context, issueKey, artifactID *string) (string, error) {
	pool, err := s.readyPool()
	if err != nil {
		return "", err
	}
	return projectOf(ctx, pool, issueKey, artifactID)
}

// askProjectSeenByWriter is the project of ask askID (askProjectRead) as the request's writer
// reads it, under its viewer's row security, and "" for an ask the writer does not see or nobody
// holds, which the follow answers itself in its transaction.
func (s *server) askProjectSeenByWriter(ctx context.Context, askID string) (string, error) {
	pool, err := s.readyPool()
	if err != nil {
		return "", err
	}
	var project *string
	if err := pool.QueryRow(ctx, `select (`+askProjectRead+`)`, askID).Scan(&project); err != nil || project == nil {
		return "", err
	}
	return *project, nil
}

// deliveryProject is the project a comment's or a message's delivery is of, its issue's, else its
// document's, read as the server (sightPool): a send whose writer has since lost sight of the
// issue is still judged by the project it is of.
func (s *server) deliveryProject(ctx context.Context, issueKey, artifactID *string) (string, error) {
	if issueKey == nil && artifactID == nil {
		return "", nil
	}
	pool, err := s.sightPool()
	if err != nil {
		return "", err
	}
	return projectOf(ctx, pool, issueKey, artifactID)
}

// readSight is which of sessions see project, read as the server in one statement (readSightOn),
// with the stored listener record refreshed first and read again where a verdict rests on a list
// of a record that has expired (refreshSightRecord): a write judged before its transaction opens,
// and a send. A verdict still list unread after that is one whose list Dispatch could not read,
// as when the listener does not answer, and its caller judges by nothing that rests on that list.
func (s *server) readSight(ctx context.Context, sessions []string, project string) (access.SessionSight, error) {
	pool, err := s.sightPool()
	if err != nil {
		return access.SessionSight{}, err
	}
	sight, err := s.readSightOn(ctx, pool, sessions, project)
	if err != nil || len(sight.ListExpired[project]) == 0 {
		return sight, err
	}
	s.refreshSightRecord(ctx)
	return s.readSightOn(ctx, pool, sessions, project)
}

// readSightOn is which of sessions see project, read through q in one statement
// (access.ReadSessionSight), as every judgement of the api reads it (readSight,
// refuseSessionOutsideProjectIn). With no listener configured, which lists nothing and so has no
// list to read again, the record is judged as it stands: no verdict reads as list unread.
func (s *server) readSightOn(ctx context.Context, q access.Querier, sessions []string, project string) (access.SessionSight, error) {
	sight, err := access.ReadSessionSight(ctx, q, sessions, []string{project})
	if err == nil && s.deps.Envoy == nil {
		sight.ListExpired = nil
	}
	return sight, err
}

// refreshSightRecord asks the listener again for the stored listener record, where it has expired
// (refreshListenerRecord), before a session's sight is judged by its lists. The refresh is the
// server's own work, so it runs on a context of the server's lifetime that carries no viewer and
// ends when ctx does: under a request's viewer, which wins over the system-work mark, a viewer
// that is not open would read no stored record and refresh nothing. The time it takes goes on
// ctx's access-log line as roster_wait_ms, as a read of the record's does (readRouteRoster). It
// runs with no transaction held.
func (s *server) refreshSightRecord(ctx context.Context) {
	started := time.Now()
	defer func() { accesslog.TimingOf(ctx).AddRosterWait(time.Since(started)) }()
	refresh, cancel := context.WithCancel(s.lifetime)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	s.refreshListenerRecord(refresh)
}

// refreshBeforeSightInTransaction refreshes the stored listener record before a write opens the
// transaction in which it judges a session's sight (refuseSessionOutsideProjectIn): no refresh runs
// inside a transaction, and the session the write judges is known only in it, as a reply's
// inherited target is. It refreshes only where a verdict of the rule can depend on a listener list
// anywhere, which is where any project is private (access.AnyProjectPrivate): a list decides only
// which private projects a session is shown. So a deployment with no private project, and a server
// with no listener, ask the listener nothing. A read of that which fails refreshes nothing, and the
// judgement in the transaction answers for the database.
func (s *server) refreshBeforeSightInTransaction(ctx context.Context) {
	if s.deps.Envoy == nil {
		return
	}
	pool, err := s.sightPool()
	if err != nil {
		return
	}
	if private, err := access.AnyProjectPrivate(ctx, pool); err == nil && private {
		s.refreshSightRecord(ctx)
	}
}

// sightRefusal is the refusal of a write that gives session work of project, or sends it one of
// project's items, by sight, one read of the session's sight of project (readSight, readSightOn),
// by its verdict: 503 ENVOY_UNAVAILABLE, which a later try outlasts, where the verdict rests on a
// listener list Dispatch could not read (access.SightListUnread), since neither a refusal nor the
// write may rest on that list; nil where the session sees project; and 403
// SESSION_OUTSIDE_PROJECT otherwise, naming the session, the project and what proves a session's
// sight of it, so the writer can put that right.
func (s *server) sightRefusal(sight access.SessionSight, session, project, what string) error {
	switch sight.Verdict(session, project) {
	case access.SightListUnread:
		return errorf(apicode.EnvoyUnavailable, sessionSightListExpiredText, session, project)
	case access.SightSees:
		return nil
	}
	return errorf(apicode.SessionOutsideProject, sessionOutsideProjectText, session, project, what, project, project)
}

// refusalOfSeenSession is refusal, a write's refusal by session's sight (sightRefusal), where the
// writer sees session by the rule the agents list keeps (access.SessionClause, read through q
// under the request's viewer: sessionsSeenThrough), and nil where the writer does not or refusal
// is nil. A refusal names the session, 403 SESSION_OUTSIDE_PROJECT and 503 ENVOY_UNAVAILABLE
// alike, so a refusal of a session the writer cannot see would show the writer that the session
// exists: such a write is refused nothing and made, and each of its copies is judged when it is
// sent (withheldFromDelivery, withheldFromSession, and the outbox's destinations.withheld).
// Whether the writer sees the session is read only for a session the rule refuses. The server's
// own work carries no viewer (store.ViewerFrom), as a Rewrite's side question does: its writer is
// Dispatch, which sees every session, so its refusal stands with no read. Read under the system
// work's unset viewer settings, the rule would answer that no session is seen and drop it.
func refusalOfSeenSession(ctx context.Context, q queryer, refusal error, session string) error {
	if refusal == nil {
		return nil
	}
	if _, viewed := store.ViewerFrom(ctx); !viewed {
		return refusal
	}
	seen, err := sessionsSeenThrough(ctx, q, []string{session})
	if err != nil {
		return err
	}
	if !seen[session] {
		return nil
	}
	return refusal
}

// refuseSessionsOutsideProject refuses, before the write's transaction opens, a write that gives
// each of sessions work of project, or sends it one of project's items (what), for the first of
// them that does not see project (readSight, sightRefusal) and that the writer sees
// (refusalOfSeenSession, read on the request store under the writer's viewer). project is one the
// writer reads, "" for a write of no project or on an issue or a document the writer does not see,
// which the write answers itself: such a write, and one that names no session, reads nothing here.
func (s *server) refuseSessionsOutsideProject(ctx context.Context, sessions []string, project, what string) error {
	if project == "" || len(sessions) == 0 {
		return nil
	}
	sight, err := s.readSight(ctx, sessions, project)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		refusal := s.sightRefusal(sight, session, project, what)
		if refusal == nil {
			continue
		}
		pool, err := s.readyPool()
		if err != nil {
			return err
		}
		if err := refusalOfSeenSession(ctx, pool, refusal, session); err != nil {
			return err
		}
	}
	return nil
}

// refuseSessionOutsideIssue is refuseSessionsOutsideProject for one session on issue key, its
// project read as the writer reads it (projectSeenByWriter): a session route on the issue
// (writeIssue), a claim in the session's name (claimIssueAs), a message's session target
// (judgeMessageTarget).
func (s *server) refuseSessionOutsideIssue(ctx context.Context, key, session, what string) error {
	project, err := s.projectSeenByWriter(ctx, &key, nil)
	if err != nil {
		return err
	}
	return s.refuseSessionsOutsideProject(ctx, []string{session}, project, what)
}

// refuseSessionOutsideProjectIn is the refusal of sightRefusal judged inside the write's
// transaction tx, for a session the write knows only there, a reply's inherited target: the
// session's ties and the listener record are read as the owner (store.AsOwner), never under the
// writer's row security, and whether the writer sees the session under the writer's viewer, on tx
// itself (refusalOfSeenSession). It refreshes nothing, so the write refreshes the record before tx
// opens (refreshBeforeSightInTransaction), and a verdict that still depends on an expired list is
// 503 ENVOY_UNAVAILABLE.
func (s *server) refuseSessionOutsideProjectIn(ctx context.Context, tx pgx.Tx, session, project, what string) error {
	if project == "" {
		return nil
	}
	var sight access.SessionSight
	if err := store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		var err error
		sight, err = s.readSightOn(ctx, tx, []string{session}, project)
		return err
	}); err != nil {
		return err
	}
	return refusalOfSeenSession(ctx, tx, s.sightRefusal(sight, session, project, what), session)
}

// sessionTargets is the session each of targets names (session:<id>), in order; a role names none
// until a resolution names its holder (resolvedRoleHolders).
func sessionTargets(targets []string) []string {
	var sessions []string
	for _, target := range targets {
		if route, err := model.ParseRoute(target); err == nil && route.Kind == "session" {
			sessions = append(sessions, route.ID)
		}
	}
	return sessions
}

// resolvedRoleHolders is the session each role mention of mentions resolved to, in order: the
// holders a comment's role mentions name only once they are resolved (resolveCommentDeliveries).
// A role mention whose resolution names no holder is judged when its send names one
// (withheldFromDelivery).
func resolvedRoleHolders(mentions []ResolvedMention) []string {
	var holders []string
	for _, mention := range mentions {
		if route, err := model.ParseRoute(mention.Target); err == nil && route.Kind == "role" && mention.SessionID != nil {
			holders = append(holders, *mention.SessionID)
		}
	}
	return holders
}

// messageTargetJudgement is what createStoredMessage's check of its target before the
// transaction (judgeMessageTarget) leaves for the rest of the write: the issue's project as the
// writer reads it, which the transaction judges an inherited session target by, "" where nothing
// is judged, and the resolution of a role target, which the message's first send takes as its own
// (deliverMessageWith).
type messageTargetJudgement struct {
	project  string
	resolved *ResolvedMention
}

// judgeMessageTarget refuses, before the message's transaction opens, a targeted message on issue
// issueKey whose target does not see the issue's project as the writer reads it: a session target
// (refuseSessionOutsideIssue), and a role target's holder - the session the listener names for the
// role now (resolveMentionTarget), which the message's first send reaches - since the role's
// resolution is a listener call. A role no session holds now names nobody to judge, and its later
// holder is judged at its send (withheldFromDelivery). A person's reply that names no target
// inherits its thread root's in the transaction, which judges it (refuseSessionOutsideProjectIn),
// so the stored listener record is refreshed here, before that transaction opens
// (refreshBeforeSightInTransaction). A reply on no issue reads its parent's immutable source
// metadata by key under the writer's viewer before opening the transaction, so a source-bound
// reply can refresh its recipient's listener list too. The transaction validates the whole parent
// chain and copies the source again; an ordinary direct message has no source to judge.
func (s *server) judgeMessageTarget(
	ctx context.Context, issueKey *string, input createMessageInput, delivery string, actor model.Actor,
) (messageTargetJudgement, error) {
	inherits := input.Target == nil && input.InReplyTo != nil && actor.Kind == "user"
	if input.Target == nil && !inherits {
		return messageTargetJudgement{}, nil
	}
	var project string
	var err error
	if input.sourceProject != nil {
		project = *input.sourceProject
	} else if issueKey != nil {
		project, err = s.projectSeenByWriter(ctx, issueKey, nil)
	} else if input.InReplyTo != nil {
		// Invalid parents keep loadMessageReplyParent's original refusal. A hidden parent has
		// no source here and is refused there exactly as a missing one.
		if id, parseErr := uuid.Parse(*input.InReplyTo); parseErr == nil {
			pool, readyErr := s.readyPool()
			if readyErr != nil {
				return messageTargetJudgement{}, readyErr
			}
			err = pool.QueryRow(ctx, `
				select coalesce((select source_project from messages where id = $1::uuid), '')`, id.String()).Scan(&project)
		}
	}
	if err != nil || project == "" {
		return messageTargetJudgement{}, err
	}
	judged := messageTargetJudgement{project: project}
	if inherits {
		s.refreshBeforeSightInTransaction(ctx)
		return judged, nil
	}
	route, err := model.ParseRoute(*input.Target)
	switch {
	case err != nil:
		return judged, nil
	case route.Kind == "session":
		return judged, s.refuseSessionsOutsideProject(ctx, []string{route.ID}, project, "be sent this message")
	case route.Kind == "role":
		resolved := s.resolveMentionTarget(ctx, *input.Target, delivery, 0)
		judged.resolved = &resolved
		if resolved.SessionID != nil {
			return judged, s.refuseSessionsOutsideProject(ctx, []string{*resolved.SessionID}, project, "be sent this message")
		}
	}
	return judged, nil
}

// withheldFromSession is the failure a delivery to session of the issue issueKey, else of the
// document artifactID, records instead of its send, and "" when the send may go: the session sees
// the delivery's project (deliveryProject, readSight), or the delivery is of no project, a direct
// message or a file of an agent's conversation. A session that does not see the project is
// withheld for good, under deliverymask.ProjectWithheldPrefix (deliverymask.WithheldText): nothing
// was sent, and no later try sends it, so retryableDeliveryFailure does not retry it, and Dispatch
// queues nothing in the listener's place (mayQueueForUnknownSession reads only
// deliverymask.NoLiveSessionPrefix). A sight that could not be read withholds the send too, under
// sightUnreadPrefix, which a later try outlasts, rather than for good.
//
// Where the verdict rests on a listener list and the stored listener record has expired, the
// record is refreshed first (readSight): a send of the sender's lane, a Retry or the delivery sweep
// has no request whose reader refreshed it. A record still expired after the refresh, as when the
// listener does not answer, is a list Dispatch could not read, so the send fails under
// listenerUnreachablePrefix, which a later try outlasts (retryableDeliveryFailure).
func (s *server) withheldFromSession(ctx context.Context, session string, issueKey, artifactID *string) string {
	project, err := s.deliveryProject(ctx, issueKey, artifactID)
	if err != nil {
		return sightUnreadPrefix + "could not read the project of the delivery to session " + session + ", so nothing was sent: " + err.Error()
	}
	return s.withheldFromProject(ctx, session, project)
}

// withheldFromProject is withheldFromSession's verdict for a delivery whose project is known: ""
// for a delivery of no project, and otherwise the failure its send records instead when session
// does not see project now, or when that sight could not be read.
func (s *server) withheldFromProject(ctx context.Context, session, project string) string {
	if project == "" {
		return ""
	}
	sight, err := s.readSight(ctx, []string{session}, project)
	if err != nil {
		return sightUnreadPrefix + "could not read whether session " + session + " sees project " + project + ", so nothing was sent: " + err.Error()
	}
	switch sight.Verdict(session, project) {
	case access.SightListUnread:
		return listenerUnreachablePrefix + "the stored listener record has expired and the listener did not answer again, " +
			"so Dispatch could not read whether session " + session + " sees project " + project + " and sent nothing"
	case access.SightHidden:
		return deliverymask.WithheldText(session, project)
	}
	return ""
}

// withheldFromMessage is withheldFromSession for one try of a targeted message's attempt to
// session, and for the copy Dispatch queues for it: a message of an issue by its issue's project
// as the server reads it at this try (withheldFromSession), and a message of no issue by the
// project whose text it carries (messages.source_project), which its claim read from the message's
// locked row (pendingMessageDelivery.project) and which no write changes once the message is
// stored. A message of no issue that carries none - a direct message, a broadcast's copy - is
// judged by nothing, as before.
func (s *server) withheldFromMessage(ctx context.Context, session string, message model.Message, pending pendingMessageDelivery) string {
	if message.IssueKey != nil {
		return s.withheldFromSession(ctx, session, message.IssueKey, nil)
	}
	return s.withheldFromProject(ctx, session, pending.project)
}

// withheldFromDelivery is withheldFromSession for one try's resolved target, before its send
// (sendResolvedDelivery): "" for a target that names no session or carries a resolve error, whose
// send records that failure itself.
func (s *server) withheldFromDelivery(ctx context.Context, target ResolvedMention, issueKey, artifactID *string) string {
	if target.ResolveError != "" || target.SessionID == nil {
		return ""
	}
	return s.withheldFromSession(ctx, *target.SessionID, issueKey, artifactID)
}
