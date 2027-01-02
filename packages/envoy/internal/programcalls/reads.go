package programcalls

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const (
	registrationView = "registration"
	listReadsAtOnce  = 16
)

var (
	errSessionsUnread = errors.New("the listener cannot read now which sessions run")
	subagentTitle     = regexp.MustCompile(`\(@[^)]+ subagent\)$`)
)

func (f *Front) serveRead(w http.ResponseWriter, r *http.Request, read func(ctx context.Context, c *call) (any, error)) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ctx, cancel := clock.WithShownTimeout(f.clock, r.Context(), requestBudget)
	defer cancel()
	answer, err := read(ctx, f.newCall(r))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

func (f *Front) serveRole(w http.ResponseWriter, r *http.Request) {
	f.serveRead(w, r, func(ctx context.Context, c *call) (any, error) {
		return c.holderOf(ctx, strings.TrimPrefix(r.URL.Path, rolesRoute))
	})
}

func (c *call) holderOf(ctx context.Context, name string) (any, error) {
	if name == "" {
		return nil, invalid("role is required", "role")
	}
	if err := c.hold.roleRefusal(name); err != nil {
		return nil, err
	}
	role, _ := readRole(name)
	if c.isDispatch(c.caller) {
		return nil, c.roles.throughListener(role)
	}
	var asks *roleCaller
	if session := c.caller.Token.Session; session != "" {
		caller, err := c.roleCaller(session)
		if err != nil {
			return nil, err
		}
		asks = &caller
	}
	held, err := c.resolve(ctx, asks, role)
	if err != nil {
		return nil, err
	}
	if held.session != "" {
		hidden, err := c.hides(ctx, held.session)
		if err != nil {
			return nil, err
		}
		if hidden {
			held = roleHolder{state: roles.Unclaimed}
		}
	}
	if held.state != roles.Live {
		answer := holderRefusal(role, held, nil)
		return nil, &refused{status: http.StatusNotFound, outcome: holderOutcome(held), text: answer.Error, body: answer}
	}
	return listenerwire.RoleHolder{
		Capabilities:     append([]string{}, held.record.Capabilities...),
		ClientInstanceID: held.process,
		Dir:              held.record.Dir,
		HandedBack:       held.handedBack,
		Holder:           held.session,
		HolderEpoch:      held.epoch,
		HolderState:      held.sessionState,
		Host:             cmp.Or(held.record.Host, held.record.MachineID),
		LastSeen:         new(held.lastSeen),
		MachineID:        held.record.MachineID,
		Role:             role,
		Title:            held.record.Title,
	}, nil
}

func (f *Front) serveSession(w http.ResponseWriter, r *http.Request) {
	f.serveRead(w, r, func(ctx context.Context, c *call) (any, error) {
		return c.session(ctx, strings.TrimPrefix(r.URL.Path, registryRoute), r.URL.Query())
	})
}

func (c *call) session(ctx context.Context, sessionID string, query url.Values) (any, error) {
	view := query.Get("view")
	switch {
	case sessionID == "":
		return nil, invalid("session_id is required", "session_id")
	case isAlias(sessionID):
		return nil, forbidden("task subagent addresses have no session registry entry", "session_id")
	case view != "" && view != registrationView:
		return nil, invalid("view must be "+registrationView, "view")
	case !native.ValidNativeSessionID(sessionID):
		return nil, unknownSession(sessionID)
	}
	hidden, err := c.hides(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if hidden {
		return nil, unknownSession(sessionID)
	}
	held, err := c.hear(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	now := c.clock.Now()
	state := held.StateAt(now)
	newest, _ := newestOf(held.SessionPresence)
	if view == registrationView && len(held.Entries) > 0 {
		return listenerwire.SessionRegistration{
			SessionID: sessionID, State: state, LastSeen: millis(newest.StoredAt), UpdatedAt: millis(newest.StoredAt),
			ClientInstanceID: newest.ClientInstanceID,
		}, nil
	}
	include := strings.Split(query.Get("include"), ",")
	withStopped := view == "" && slices.Contains(include, listenerwire.SendStopped)
	withUnresponsive := view == "" && (withStopped || slices.Contains(include, listenerwire.SessionUnresponsive))
	if state == listenerwire.SessionLive || withUnresponsive && state == listenerwire.SessionUnresponsive {
		return c.runningSession(ctx, held.SessionPresence, now)
	}
	if held.absenceUnknown(now) {
		return nil, errAbsenceUnknown
	}
	last, err := c.listOf(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	lastSeen := millis(newest.StoredAt)
	if last != nil {
		lastSeen = max(lastSeen, millis(last.at))
	}
	if !withStopped || last == nil || last.Kind() == listentry.MoveEnd {
		return nil, noLiveSession(sessionID, state, lastSeen)
	}
	return c.stoppedSession(held.SessionPresence, last, lastSeen)
}

func (c *call) runningSession(ctx context.Context, held presence.SessionPresence, now time.Time) (any, error) {
	info := sessionInfo(held, now)
	last, err := c.listOf(ctx, held.SessionID)
	if err != nil {
		return nil, err
	}
	if last != nil {
		if info.Topics, err = c.hold.shownTopics(last.List.Topics); err != nil {
			return nil, err
		}
	}
	rolesOf, err := c.rolesShown(ctx)
	if err != nil {
		return nil, err
	}
	if info.Roles, err = c.hold.shownRoles(rolesOf[held.SessionID]); err != nil {
		return nil, err
	}
	return info, nil
}

func (c *call) stoppedSession(held presence.SessionPresence, last *listEntry, lastSeen int64) (any, error) {
	topics, err := c.hold.shownTopics(last.List.Topics)
	if err != nil {
		return nil, err
	}
	_, record := newestOf(held)
	return listenerwire.StoppedSessionInfo{
		SessionID: held.SessionID, State: listenerwire.SendStopped, LastSeen: lastSeen, Title: record.Title,
		Capabilities: append([]string{}, record.Capabilities...), Topics: topics, FromRecord: true,
	}, nil
}

// rolesShown is the roles of each session, and nil for Dispatch, which asks the role service itself.
func (c *call) rolesShown(ctx context.Context) (map[string][]string, error) {
	if c.isDispatch(c.caller) {
		return nil, nil
	}
	return c.heldRoles(ctx)
}

func (f *Front) serveSessions(w http.ResponseWriter, r *http.Request) {
	f.serveRead(w, r, func(ctx context.Context, c *call) (any, error) {
		query, bad := listenerwire.ParseSessionsRawQuery(r.URL.RawQuery)
		if bad != nil {
			var fields []string
			if bad.Key != "" {
				fields = []string{bad.Key}
			}
			return nil, invalid(bad.Reason, fields...)
		}
		rows, err := c.sessions(ctx, query)
		if err == nil && query.Limit > 0 {
			w.Header().Set(listenerwire.SessionsTotalHeader, strconv.Itoa(len(rows)))
			rows = rows[:min(len(rows), query.Limit)]
		}
		return rows, err
	})
}

func (c *call) sessions(ctx context.Context, query listenerwire.SessionsQuery) ([]listenerwire.SessionInfo, error) {
	held, err := c.readPresences(ctx)
	if err != nil {
		c.logger.Warn("listener could not read the presence of the sessions", slog.String("error", err.Error()))
		return nil, errSessionsUnread
	}
	lists, err := c.followers.List(ctx)
	switch {
	case errors.Is(err, store.ErrListsBehind):
		return nil, listsRefilling()
	case err != nil:
		return nil, err
	}
	topicsOf := make(map[string][]string, len(lists))
	for _, list := range lists {
		topicsOf[list.SessionID] = list.Topics
	}
	rolesOf, err := c.rolesShown(ctx)
	if err != nil {
		return nil, err
	}
	now := c.clock.Now()
	rows := make([]listenerwire.SessionInfo, 0, len(held))
	for _, session := range held {
		info := sessionInfo(session, now)
		if info.State == listenerwire.SessionLive || query.IncludeUnresponsive && info.State == listenerwire.SessionUnresponsive {
			rows = append(rows, info)
		}
	}
	rows = slices.DeleteFunc(rows, func(info listenerwire.SessionInfo) bool { return !selected(query, info) })
	if rows, err = c.withoutHidden(ctx, rows); err != nil {
		return nil, err
	}
	for i := range rows {
		id := rows[i].SessionID
		if rows[i].Topics, err = c.hold.shownTopics(topicsOf[id]); err != nil {
			return nil, err
		}
		if rows[i].Roles, err = c.hold.shownRoles(rolesOf[id]); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(rows, func(a, b listenerwire.SessionInfo) int { return cmp.Compare(a.SessionID, b.SessionID) })
	return rows, nil
}

func listsRefilling() *refused {
	const text = "envoy: the agent list is refilling; try again in a moment"
	return &refused{
		status: http.StatusServiceUnavailable, outcome: outcomeBusUnavailable, text: text, retryAfter: "5",
		body: listenerwire.APIError{Code: listenerwire.CodeRefilling, Error: text},
	}
}

func selected(query listenerwire.SessionsQuery, info listenerwire.SessionInfo) bool {
	switch {
	case query.IDs != nil && !slices.Contains(query.IDs, info.SessionID),
		!strings.Contains(info.Dir, query.Dir),
		!strings.Contains(info.Title, query.Title),
		query.Machine != "" && info.Host != query.Machine && info.MachineID != query.Machine,
		query.OmitSubagents && subagentTitle.MatchString(info.Title),
		query.OmitUntitled && info.Title == "":
		return false
	}
	return !slices.Contains(query.ExcludeIDs, info.SessionID)
}

// withoutHidden leaves out each session that the caller may not see. One whose list cannot be understood is
// left out too, so that one bad list does not end each answer.
func (c *call) withoutHidden(ctx context.Context, rows []listenerwire.SessionInfo) ([]listenerwire.SessionInfo, error) {
	if !c.hold.mayHide() {
		return rows, nil
	}
	hidden := make(map[string]bool, len(rows))
	answers := make([]bool, len(rows))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(listReadsAtOnce)
	for i, row := range rows {
		group.Go(func() (err error) {
			answers[i], err = c.hides(ctx, row.SessionID)
			if errors.Is(err, errMalformedList) {
				answers[i], err = true, nil
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	for i, row := range rows {
		hidden[row.SessionID] = answers[i]
	}
	return slices.DeleteFunc(rows, func(info listenerwire.SessionInfo) bool { return hidden[info.SessionID] }), nil
}
