package programcalls

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const (
	requestBudget        = contracts.ListenerCallTimeout * 7 / 10
	messageBudget        = contracts.ListenerCallTimeout - time.Second
	sessionReadTimeout   = time.Second
	stampReadTimeout     = time.Second
	holderReadTimeout    = 2 * time.Second
	presenceListReadWait = 5 * time.Second
	deliveryFromTheLog   = "consumer"
)

var (
	errListUnread     = errors.New("the listener cannot read the list of a session now")
	errMalformedList  = errors.New("the last list of a session in the log cannot be understood")
	errPresenceUnread = errors.New("the listener cannot read now whether the session runs")
	errAbsenceUnknown = errors.New("nobody can say now whether the session runs, since the service that hears it was away")
)

// call is one request of one caller. It reads the list of each session once.
type call struct {
	*Front
	caller Caller
	hold   *hold

	mu    sync.Mutex
	lists map[string]*listEntry
}

func (f *Front) newCall(r *http.Request) *call {
	c := &call{Front: f, caller: f.callerOf(r), lists: map[string]*listEntry{}}
	if !c.caller.Broker {
		c.caller.Token = ciphertoken.Caller{}
	}
	if !f.isDispatch(c.caller) {
		c.hold = &hold{
			allowed: c.caller.Token.Projects, issued: c.caller.Token.NamedProjects(),
			session: c.caller.Token.Session, private: f.private,
		}
	}
	return c
}

type listEntry struct {
	listentry.Entry
	seq   uint64
	at    time.Time
	scope native.CanonicalScope
}

func (e *listEntry) rights() rights {
	if e == nil {
		return rights{}
	}
	return rights{projects: e.scope.Projects, known: true}
}

func (e *listEntry) node(sessionID string) mailrules.HandoverNode {
	node := mailrules.HandoverNode{Session: sessionID, Known: true, OnNewPath: true}
	if e == nil {
		return node
	}
	node.Number, node.OnNewPath = e.seq, e.Kind() != listentry.MoveEnd
	if first := e.List.FirstSeq; first != nil {
		node.FirstNumber = *first
	}
	if handover := e.List.Handover; handover != nil {
		node.To = handover.To
	}
	return node
}

// listOf is the last entry of the session's list in the log, and nil where the log has none. Its errors name
// no session, since the caller may not know the one that was read.
func (c *call) listOf(ctx context.Context, sessionID string) (*listEntry, error) {
	c.mu.Lock()
	last, read := c.lists[sessionID]
	c.mu.Unlock()
	if read || !native.ValidNativeSessionID(sessionID) {
		return last, nil
	}
	ctx, cancel := clock.WithShownTimeout(c.clock, ctx, sessionReadTimeout)
	defer cancel()
	last, err := readList(ctx, c.client, sessionID)
	if err != nil {
		c.logger.Warn("listener could not read the last list of a session", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		if errors.Is(err, errMalformedList) {
			return nil, errMalformedList
		}
		return nil, errListUnread
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lists[sessionID] = last
	return last, nil
}

func readList(ctx context.Context, client *bus.Client, sessionID string) (*listEntry, error) {
	stored, err := client.LastStoredMessage(ctx, native.SessionListPrefix+sessionID)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lines, err := listenerwire.ParseStoredHeaderBlock(stored.HeaderBlock)
	header := make(map[string][]string, len(lines))
	for _, line := range lines {
		header[line.Key] = append(header[line.Key], line.Value)
	}
	last := &listEntry{seq: stored.Sequence, at: stored.Time}
	if err == nil {
		last.Entry, err = listentry.Decode(header, stored.Data)
	}
	if err == nil {
		err = json.Unmarshal(last.List.Scope, &last.scope)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: number %d: %w", errMalformedList, stored.Sequence, err)
	}
	return last, nil
}

// namesAlias says whether the session's list names the direct topic of its task subagent alias itself. A
// wildcard names no address.
func (c *call) namesAlias(ctx context.Context, sessionID, alias string) (bool, error) {
	last, err := c.listOf(ctx, sessionID)
	if err != nil || last == nil || last.Kind() != listentry.OwnList {
		return false, err
	}
	subject := contracts.LegacyAgentSubject(alias)
	return slices.ContainsFunc(last.List.Topics, func(topic string) bool {
		twin, _ := contracts.LegacyTwin(topic)
		return topic == subject || twin == subject
	}), nil
}

// readerOf is the session that gets the mail of sessionID, which another session can have replaced, and
// empty where nobody gets it.
func (c *call) readerOf(ctx context.Context, sessionID string) (string, error) {
	last, err := c.listOf(ctx, sessionID)
	if err != nil {
		return "", err
	}
	way := []mailrules.HandoverNode{last.node(sessionID)}
	for next := way[0].To; next != ""; next = way[len(way)-1].To {
		if slices.ContainsFunc(way, func(node mailrules.HandoverNode) bool { return node.Session == next }) {
			break
		}
		entry, err := c.listOf(ctx, next)
		if err != nil {
			return "", err
		}
		way = append(way, entry.node(next))
	}
	end := mailrules.FollowHandovers(sessionID, way)
	if end.Nowhere {
		return "", nil
	}
	return cmp.Or(end.End, sessionID), nil
}

type heard struct {
	presence.SessionPresence
	service    presence.ServiceRecord
	serviceErr error
}

func (h heard) absenceUnknown(now time.Time) bool { return !h.service.AbsenceKnown(now) }

// hear reads the service's record before the session: an absence counts only where the service was there
// before the session was found missing.
func (f *Front) hear(ctx context.Context, sessionID string) (heard, error) {
	js, err := jetstream.New(f.client.Connection())
	if err != nil {
		return heard{}, err
	}
	held, _, err := bus.BoundedOnConnection(ctx, f.client, func() (held heard, err error) {
		held.service, held.serviceErr = presence.ReadServiceRecord(ctx, js, native.ReadServiceKey)
		held.SessionPresence, err = presence.ReadSession(ctx, js, sessionID)
		return held, err
	})
	if err != nil {
		f.logger.Warn("listener could not read the presence of a session", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return heard{}, errPresenceUnread
	}
	if held.serviceErr != nil {
		f.logger.Warn("listener could not read the record of the service that hears the sessions", slog.String("session_id", sessionID), slog.String("error", held.serviceErr.Error()))
	}
	return held, nil
}

type heardSessions struct {
	sessions   []presence.SessionPresence
	service    presence.ServiceRecord
	serviceErr error
}

// hearSessions is hear for several sessions: those of ids, or all that the service heard in the last hour where
// ids is nil.
func (f *Front) hearSessions(ctx context.Context, ids []string) (heardSessions, error) {
	js, err := jetstream.New(f.client.Connection())
	if err != nil {
		return heardSessions{}, err
	}
	held, _, err := bus.BoundedOnConnection(ctx, f.client, func() (held heardSessions, err error) {
		held.service, held.serviceErr = presence.ReadServiceRecord(ctx, js, native.ReadServiceKey)
		if ids == nil {
			held.sessions, err = presence.ListSessions(ctx, js, f.clock.Now())
			return held, err
		}
		named, err := presence.ReadSessions(ctx, js, slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !native.ValidNativeSessionID(id) }))
		held.sessions = slices.Collect(maps.Values(named))
		return held, err
	})
	if err == nil && held.serviceErr != nil {
		f.logger.Warn("listener could not read the record of the service that hears the sessions", slog.String("error", held.serviceErr.Error()))
	}
	return held, err
}

// runningSessions holds in live the sessions that run. One that is not there may run too, unless absenceKnown.
type runningSessions struct {
	live         map[string]bool
	absenceKnown bool
}

func (f *Front) readRunning(ctx context.Context) (runningSessions, error) {
	held, err := f.hearSessions(ctx, nil)
	if err != nil {
		return runningSessions{}, err
	}
	now := f.clock.Now()
	running := runningSessions{live: make(map[string]bool, len(held.sessions)), absenceKnown: held.service.AbsenceKnown(now)}
	for _, session := range held.sessions {
		if session.StateAt(now) == listenerwire.SessionLive {
			running.live[session.SessionID] = true
		}
	}
	return running, nil
}

func newestOf(held presence.SessionPresence) (presence.PresenceEntry, native.Presence) {
	if len(held.Entries) == 0 {
		return presence.PresenceEntry{}, native.Presence{}
	}
	newest := slices.MaxFunc(held.Entries, func(a, b presence.PresenceEntry) int { return a.StoredAt.Compare(b.StoredAt) })
	return newest, recordOf(newest)
}

func recordOf(entry presence.PresenceEntry) native.Presence {
	if entry.Record == nil {
		return native.Presence{}
	}
	return *entry.Record
}

func millis(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

func sessionInfo(held presence.SessionPresence, now time.Time) listenerwire.SessionInfo {
	newest, record := newestOf(held)
	return listenerwire.SessionInfo{
		SessionID:        held.SessionID,
		State:            held.StateAt(now),
		MachineID:        record.MachineID,
		Host:             cmp.Or(record.Host, record.MachineID),
		MachineLabel:     record.MachineLabel,
		TmuxPlace:        tmuxPlace(record.TmuxPlace),
		Dir:              record.Dir,
		Title:            record.Title,
		Capabilities:     append([]string{}, record.Capabilities...),
		SelfSubscribed:   true,
		Topics:           []string{},
		Roles:            []string{},
		UpdatedAt:        millis(newest.StoredAt),
		LastSeen:         millis(newest.StoredAt),
		Plugin:           record.Plugin,
		PluginVersion:    record.PluginVersion,
		Delivery:         deliveryFromTheLog,
		ClientInstanceID: newest.ClientInstanceID,
	}
}

func tmuxPlace(place *native.TmuxPlace) *listenerwire.TmuxPlace {
	if place == nil {
		return nil
	}
	return &listenerwire.TmuxPlace{
		Socket: place.Socket, ServerPID: place.ServerPID, SessionName: place.SessionName,
		WindowID: place.WindowID, WindowIndex: int(place.WindowIndex), WindowName: place.WindowName,
		PaneID: place.PaneID, PaneIndex: int(place.PaneIndex), Layout: place.Layout, Zoomed: place.Zoomed,
	}
}

// recipient is what a send needs to know of the session it goes to. unknown says why nobody can tell
// whether the session runs, and is nil where that is known. onRecord is of a session with no list that does not
// run: the login service knows it, or unread says why nobody can tell.
type recipient struct {
	last         *listEntry
	onRecord     bool
	unread       error
	state        listenerwire.SessionState
	lastSeen     int64
	title        string
	capabilities []string
	unknown      error
}

func (r recipient) runs() bool { return r.state == listenerwire.SessionLive }

// absence is why no message goes to sessionID, and nil where the session runs or can run again.
func (r recipient) absence(sessionID string) error {
	switch {
	case r.last != nil && r.last.Kind() == listentry.MoveEnd:
		return unknownSession(sessionID)
	case r.last != nil, r.state != listenerwire.SessionGone, r.onRecord:
		return nil
	case r.unread != nil, r.unknown != nil:
		return cmp.Or(r.unread, r.unknown)
	}
	return unknownSession(sessionID)
}

func (c *call) recipientOf(ctx context.Context, sessionID string, last *listEntry) recipient {
	found := c.presentRecipient(ctx, sessionID, last)
	if last == nil && found.state == listenerwire.SessionGone {
		found.onRecord, found.unread = c.onRecord(ctx, sessionID)
	}
	return found
}

func (c *call) presentRecipient(ctx context.Context, sessionID string, last *listEntry) recipient {
	found := recipient{last: last, state: listenerwire.SessionGone}
	if last != nil {
		found.lastSeen = millis(last.at)
	}
	ctx, cancel := clock.WithShownTimeout(c.clock, ctx, sessionReadTimeout)
	defer cancel()
	reader, err := c.readerOf(ctx, sessionID)
	if err != nil {
		found.unknown = errPresenceUnread
		return found
	}
	if reader == "" {
		return found
	}
	held, err := c.hear(ctx, reader)
	if err != nil {
		found.unknown = err
		return found
	}
	now := c.clock.Now()
	newest, record := newestOf(held.SessionPresence)
	found.state, found.title, found.capabilities = held.StateAt(now), record.Title, record.Capabilities
	found.lastSeen = max(found.lastSeen, millis(newest.StoredAt))
	if !found.runs() && held.absenceUnknown(now) {
		found.unknown = errAbsenceUnknown
	}
	return found
}

// stamp is what a message says of its sender. It holds more than the id only where readers, the projects of
// those who read the message, may see that session.
func (c *call) stamp(ctx context.Context, sessionID string, readers []string) *contracts.EnvelopeSender {
	if sessionID == "" {
		return nil
	}
	sender := &contracts.EnvelopeSender{SessionID: sessionID}
	if err := c.fillStamp(ctx, sender, readers); err != nil {
		c.logger.Warn("listener could not read all that a message says of its sender, so the message leaves it out",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
	return sender
}

func (c *call) fillStamp(ctx context.Context, sender *contracts.EnvelopeSender, readers []string) error {
	judge := &hold{allowed: readers, private: c.private}
	if _, err := judge.unnamed(); err != nil {
		return err
	}
	ctx, cancel := clock.WithShownTimeout(c.clock, ctx, stampReadTimeout)
	defer cancel()
	last, err := c.listOf(ctx, sender.SessionID)
	if err != nil {
		return err
	}
	if hidden, err := judge.hides(last.rights()); hidden || err != nil {
		return err
	}
	held, err := judge.shownRoles(c.holders.newest()[sender.SessionID])
	if err != nil {
		return err
	}
	if len(held) > 0 {
		sender.Roles = held
	}
	if !native.ValidNativeSessionID(sender.SessionID) {
		return nil
	}
	heard, err := c.hear(ctx, sender.SessionID)
	if err != nil {
		return err
	}
	_, record := newestOf(heard.SessionPresence)
	sender.Title, sender.Machine, sender.Cwd = record.Title, record.MachineID, record.Dir
	return nil
}
