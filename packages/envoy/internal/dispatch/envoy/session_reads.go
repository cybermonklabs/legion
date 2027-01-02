package envoy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

// Session states, as the listener computes them from a registration record's own age
// (packages/envoy/internal/session's StateOf): a session is live, unresponsive or gone, and a
// row's absence from a list is never what says so. StateUnresponsive is a session past the
// listener's live window and inside its gone horizon: it is stalled, not dead, so it keeps its
// role and issue claims, a message sent to it is stored for it, and nothing starts a
// replacement for it (dispatch://INFRA-392).
//
// StateStopped is a fourth answer, which only SessionIncludingStopped gives; the listener writes
// listenerwire.SendStopped for it.
const (
	StateLive         = listenerwire.SessionLive
	StateUnresponsive = listenerwire.SessionUnresponsive
	StateGone         = listenerwire.SessionGone
	StateStopped      = listenerwire.SendStopped
)

const includeUnresponsive = "?include=" + StateUnresponsive

const includeUnresponsiveAndStopped = includeUnresponsive + "," + StateStopped

// Session is Dispatch's reading of one Envoy listener session, live, unresponsive or, on
// SessionIncludingStopped's answer alone, stopped. It is built from the listener's own answers,
// listenerwire.SessionInfo for a registry read or the list (sessionOf) and listenerwire.RoleHolder
// for a role lookup (Role), and keeps what Dispatch uses of them. Its JSON names are Dispatch's:
// its route roster stores the rows (api/core/issue_route_status.go) and GET /api/v1/agents answers them.
// HolderEpoch is the epoch of the role's claim in an answer of Role, 0 where that answer told none, and no part
// of the JSON. Nor is ModesUnknown, which says that the session's presence does not decode, so that its empty
// Capabilities tell nothing.
type Session struct {
	SessionID    string                  `json:"session_id"`
	Title        string                  `json:"title"`
	Dir          string                  `json:"dir"`
	MachineID    string                  `json:"machine_id"`
	Host         string                  `json:"host"`
	MachineLabel string                  `json:"machine_label,omitempty"`
	TmuxPlace    *listenerwire.TmuxPlace `json:"tmux_place,omitempty"`
	Roles        []string                `json:"roles"`
	Capabilities []string                `json:"capabilities"`
	LastSeen     int64                   `json:"last_seen"`
	State        string                  `json:"state"`
	FromRecord   bool                    `json:"from_record,omitempty"`
	HolderEpoch  uint64                  `json:"-"`
	ModesUnknown bool                    `json:"-"`
}

func (s *Session) normalize(sessionID string) {
	if s.SessionID == "" {
		s.SessionID = sessionID
	}
	if s.Roles == nil {
		s.Roles = []string{}
	}
	if s.Capabilities == nil {
		s.Capabilities = []string{}
	}
	if s.State == "" {
		s.State = StateLive
	}
}

func sessionOf(info listenerwire.SessionInfo, sessionID string) Session {
	session := Session{
		SessionID:    info.SessionID,
		Title:        info.Title,
		Dir:          info.Dir,
		MachineID:    info.MachineID,
		Host:         info.Host,
		MachineLabel: info.MachineLabel,
		TmuxPlace:    info.TmuxPlace,
		Roles:        info.Roles,
		Capabilities: info.Capabilities,
		LastSeen:     info.LastSeen,
		State:        string(info.State),
		FromRecord:   info.FromRecord,
	}
	session.normalize(sessionID)
	return session
}

// Sessions returns every session the listener lists asked with include=unresponsive, each carrying
// its own State: each it holds a registration for, live and unresponsive alike, and each it holds
// none for within its gone horizon whose known-session record it holds and whose plugin answers
// its probe of the session's relay subject, or that it had no time to probe, unresponsive, built
// from that record as sessionOf reads it. It answers ErrRefilling (a *RefillingError) while the
// listener refuses the list as refilling, or ErrUnavailable, a list whose probe of such a session
// failed among them. A caller tests each row's State, never its membership of the list: a list
// without the unresponsive rows reads every stalled session as ended. The listener can always tell,
// so absenceUnknown is false.
func (c *Client) Sessions(ctx context.Context) (sessions []Session, absenceUnknown bool, err error) {
	rows, err := c.listSessions(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	sessions = make([]Session, len(rows))
	for index, row := range rows {
		sessions[index] = sessionOf(row, row.SessionID)
	}
	return sessions, false, nil
}

// SessionsByID returns the sessions of ids the listener holds a registration for, live and
// unresponsive alike, each carrying its own State, read with GET /v1/sessions?ids= in groups of
// at most listenerwire.MaxSessionQueryIDs ids, the most one read of the listener takes, in the
// order each answer lists them. It asks nothing for no ids. A listener that ignores ids= answers
// its whole list, sessions the read did not ask for among them: such an answer is refused as
// ErrUnavailable, logged at Error naming the route, the first session not asked for and how many
// the read asked for, so no caller takes a session it did not ask about for one it did. Its other
// failures are Sessions'.
func (c *Client) SessionsByID(ctx context.Context, ids []string) ([]Session, error) {
	const route = "GET /v1/sessions"
	sessions := make([]Session, 0, len(ids))
	for group := range slices.Chunk(ids, listenerwire.MaxSessionQueryIDs) {
		rows, err := c.listSessions(ctx, group)
		if err != nil {
			return nil, err
		}
		asked := make(map[string]struct{}, len(group))
		for _, id := range group {
			asked[id] = struct{}{}
		}
		for _, row := range rows {
			if _, ok := asked[row.SessionID]; !ok {
				c.logger.Error("dispatch: the Envoy listener answered a session the sessions read did not ask for, so the answer is refused",
					"route", route, "session", row.SessionID, "asked", len(group))
				return nil, fmt.Errorf("%w: %s answered a session the read did not ask for among its %d ids",
					ErrUnavailable, route, len(group))
			}
			sessions = append(sessions, sessionOf(row, row.SessionID))
		}
	}
	return sessions, nil
}

func (c *Client) listSessions(ctx context.Context, ids []string) ([]listenerwire.SessionInfo, error) {
	call := c.newCall(http.MethodGet, "/v1/sessions")
	rows, err := call.listener().Sessions(ctx, listenerclient.SessionsQuery{IDs: ids, Unresponsive: true})
	refusal, err := call.outcome(err)
	switch {
	case err != nil:
		return nil, err
	case refusal != nil:
		return nil, keepCanceled(listFailure(refusal), ctx.Err())
	}
	return rows, nil
}

// Role resolves a role's holder and returns its current session metadata, read from the role
// answer (listenerwire.RoleHolder). A role answer names the holder's state as holder_state rather
// than state, and a holder that is only unresponsive still holds the role: the caller delivers to
// it and the message waits for it. Only a holder the listener has no live claim for at all is the
// 404 whose reason is one of the listener's no-holder reasons, which matches ErrNoRoleHolder so a
// caller can tell it from a read that failed, and carries the refusal's answering, which
// RoleAnswers reads.
//
// The listener answers an unresponsive holder either way, and both are resolved here. A 200
// naming it holder_state unresponsive is read as it stands. The 404 the lookup route writes for
// it (reason holder_lapsed, holder_state unresponsive, claim_released false) says the role
// cannot be reached right now and that its claim still stands, which is not the same as the role
// having no holder: that holder is read through the session route, which answers an unresponsive
// record like any other, so the delivery still resolves to it and its frame is stored until it
// answers again (lapsedRoleHolder).
func (c *Client) Role(ctx context.Context, role string) (Session, error) {
	call := c.newCall(http.MethodGet, "/v1/roles/"+url.PathEscape(role))
	answer, err := call.listener().Role(ctx, role)
	refusal, err := call.outcome(err)
	switch {
	case err != nil:
		return Session{}, err
	case refusal != nil:
		return c.lapsedRoleHolder(ctx, refusal)
	}
	holder := Session{
		SessionID:    answer.Holder,
		Title:        answer.Title,
		Dir:          answer.Dir,
		MachineID:    answer.MachineID,
		Host:         answer.Host,
		Roles:        []string{role},
		Capabilities: answer.Capabilities,
		State:        string(answer.HolderState),
		HolderEpoch:  answer.HolderEpoch,
	}
	if answer.LastSeen != nil {
		holder.LastSeen = *answer.LastSeen
	}
	holder.normalize(answer.Holder)
	return holder, nil
}

func (c *Client) lapsedRoleHolder(ctx context.Context, answer *listenerclient.Refusal) (Session, error) {
	var refusal listenerwire.RoleRefusal
	if err := decodeRefusal(answer, &refusal); err != nil {
		return Session{}, listenerRefusal(answer, "")
	}
	if refusal.Holder != "" && refusal.HolderState == StateUnresponsive {
		holder, err := c.Session(ctx, refusal.Holder)
		if err == nil {
			holder.HolderEpoch = refusal.HolderEpoch
			return holder, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return Session{}, err
		}
	}
	err := listenerRefusal(answer, refusal.Error)
	if roleholder.IsNoHolderReason(string(refusal.Reason)) && !errors.Is(err, ErrUnavailable) {
		return Session{}, roleRefusalError{kind: ErrNoRoleHolder, reason: err.Error(), answering: refusal.Answering}
	}
	return Session{}, err
}

// Successors returns what the listener answers for the sessions that replaced sessionID
// (listenerwire.SessionSuccessors, GET /v1/sessions/<session_id>/successors): the sessions
// whose claims named it as the session they replace, to which the listener copies what it
// had not read, and the one that its last list entry names, sorted, none for a session
// nobody replaced, and the principal of each of them and sessionID: the person or service
// of the rights in its last list entry, or what it last registered as where the new path
// does not serve it. A transport failure, a 5xx and a listener outage (listenerwire.Outage:
// a 408, a 429, a 5xx but 500) are ErrUnavailable, carrying the listener's reason, and
// ErrUnreachable too where nothing answered or the status came from in front of the listener
// (unavailableGetStatus): who replaced the session was not read, so a proxy's 408 or 429 reads
// as "ask again" rather than as "nobody replaced that session". A body that does not decode is
// ErrUnavailable as well. Any other status is the listener's own answer that it names no
// successor, an error that is not ErrUnavailable: a listener that predates the route answers its
// GET 405 through the session delete route, and that listener copies no message to a successor.
func (c *Client) Successors(ctx context.Context, sessionID string) (listenerwire.SessionSuccessors, error) {
	var answer listenerwire.SessionSuccessors
	refusal, err := c.get(ctx, "/v1/sessions/"+url.PathEscape(sessionID)+"/successors", "", &answer)
	switch {
	case err != nil:
		return listenerwire.SessionSuccessors{}, err
	case refusal == nil:
		return answer, nil
	case listenerwire.Outage(refusal.Status) || refusal.Status >= http.StatusInternalServerError:
		return listenerwire.SessionSuccessors{}, unavailableGetStatus(refusal)
	}
	return listenerwire.SessionSuccessors{}, fmt.Errorf("envoy listener: %s returned %d: it names no successor", refusal.Route, refusal.Status)
}

// Session returns one session's listener metadata, whatever its state, or ErrNotFound if the
// listener holds no record of it: a 404, or a session id the listener refuses as a KV key (a
// 400 for one outside nats.go's key alphabet or holding an empty token, a 413 for one too
// long), under which no session can have registered. Those three are "no record" rather than a
// failure because a key the bucket cannot hold names nothing a read could ever find, so a
// caller waiting on that session may stop waiting.
//
// This is the authoritative read a write makes about one session, and it answers the record's
// own State: an unresponsive session is a 200 like any other, and only the state says whether
// that session has ended. A caller asks here rather than scanning Sessions, because that list
// is answered from the listener's in-memory cache alone: a session whose cache entry is still
// being refilled is absent from the list while its record is there to be read, and a missing
// row cannot tell the two apart. A session the listener knows only by its known-session record is
// ErrNotFound here (SessionIncludingStopped reads it), unless a plugin of it answers the
// listener's probe of its relay subject: such a session runs, and comes back StateUnresponsive,
// built from that record as sessionOf reads it, so an issue claim it holds stays held for the grace
// of an unresponsive holder (contracts.IssueClaimUnresponsiveGrace), counted from the record's last
// seen. A probe the listener could not make is its retryable 503, so ErrUnavailable, never
// ErrNotFound. Every other status, a body that does not decode and a transport failure alike are
// ErrUnavailable carrying the listener's own reason, so a read the message bus did not answer reads
// as "ask again", never as "that session is gone"; only a transport failure and a listener outage
// (listenerwire.Outage: a 408, a 429, a 5xx but 500) are also ErrUnreachable, because a status the
// listener chose - a 401 for a token it refuses, say - is its answer and asking again repeats it.
func (c *Client) Session(ctx context.Context, sessionID string) (Session, error) {
	return c.readSession(ctx, sessionID, includeUnresponsive)
}

// SessionIncludingStopped is Session widened by one answer: a session the listener's registry
// holds no entry for, or one past its gone horizon, whose known-session record it still holds
// comes back as that record, with State StateStopped where the listener's probe of its relay
// subject met silence or no responders, and StateUnresponsive where a plugin of it answered, and
// the Title, Capabilities and LastSeen the record holds, rather than as ErrNotFound. It carries no
// Dir, MachineID, Host, TmuxPlace or Roles: the record holds none, so a caller that needs one of
// those needs a session whose entry stands.
//
// A delivery reads this one, and so does the subscriber list for a session with an open unsubscribe
// request; nothing else does. The listener takes a message for a stopped
// session it knows, stores it for the session's own consumer and hands it over when that session
// runs again, so refusing such a session here would throw a person's message away for a session
// that is only suspended. StateStopped is never a registry state: Session, Sessions and Role
// never answer it, so an issue claim's holder liveness (issue_claim.go), the route roster and
// role resolution (lapsedRoleHolder) never read a stopped session as one that holds anything. A
// session the listener holds neither an entry nor a record of is still ErrNotFound, which is
// what "no live session <id>" is recorded for, unless the listener's refusal says a send to it
// would now be handed to its Legion daemon (HandsOff). Every other answer, and every failure, is
// exactly Session's.
func (c *Client) SessionIncludingStopped(ctx context.Context, sessionID string) (Session, error) {
	return c.readSession(ctx, sessionID, includeUnresponsiveAndStopped)
}

// SessionPlugin reads plugin telemetry without adding fields to the session roster.
func (c *Client) SessionPlugin(ctx context.Context, sessionID string) (plugin, version string, err error) {
	info, err := c.readSessionInfo(ctx, sessionID, includeUnresponsive)
	return info.Plugin, info.PluginVersion, err
}

func (c *Client) readSession(ctx context.Context, sessionID, include string) (Session, error) {
	info, err := c.readSessionInfo(ctx, sessionID, include)
	if err != nil {
		return Session{}, err
	}
	return sessionOf(info, sessionID), nil
}

func (c *Client) readSessionInfo(ctx context.Context, sessionID, include string) (listenerwire.SessionInfo, error) {
	var info listenerwire.SessionInfo
	refusal, err := c.get(ctx, "/v1/registry/"+url.PathEscape(sessionID), include, &info)
	if err != nil {
		return listenerwire.SessionInfo{}, err
	}
	if refusal != nil {
		switch refusal.Status {
		case http.StatusNotFound:
			var body listenerwire.NoLiveSessionRefusal
			if err := decodeRefusal(refusal, &body); err != nil {
				return listenerwire.SessionInfo{}, lookupNotFoundError{}
			}
			return listenerwire.SessionInfo{}, lookupNotFoundError{handoff: body.Handoff}
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
			return listenerwire.SessionInfo{}, ErrNotFound
		}
		return listenerwire.SessionInfo{}, unavailableGetStatus(refusal)
	}
	return info, nil
}
