package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var storedSessionsStatement = `select stored.id from public.agent_sessions stored
	where stored.id = any($1::text[]) and ` + access.SessionClause("stored.id", "$2")

func storedSessions(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) ([]string, error) {
	rows, err := q.Query(ctx, storedSessionsStatement, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("query the stored sessions the caller sees: %w", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the stored sessions the caller sees: %w", err)
	}
	return stored, nil
}

const sessionIsStoredStatement = `select exists (select from public.agent_sessions where id = $1)`

// sessionIsStored tells a hidden session from an id that Dispatch has never seen. So a request may
// turn on its answer only where it claims the id as its own, or where both answer alike.
func sessionIsStored(ctx context.Context, q store.Queryer, sessionID string) (bool, error) {
	var stored bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerRecordsSessionUse, func(q store.Queryer) error {
		return q.QueryRow(ctx, sessionIsStoredStatement, sessionID).Scan(&stored)
	}); err != nil {
		return false, fmt.Errorf("read whether the session %s is stored: %w", sessionID, err)
	}
	return stored, nil
}

// noSession is an id that no session has. Every write that stores a session id refuses a blank one,
// and a message's target and an Envoy subject hold no space. Statements compare it as they compare
// any other id.
const noSession = " "

const (
	hiddenSessionReadScope = "A session that the caller may not see answers as an id that nobody has. "
	hiddenAuthorReadScope  = "A session that the caller may not see is an author of nothing. "
)

// sessionToRead is the id that a read which names session hands to its statements: session itself,
// or noSession where the caller may not see it (projectVisibleSessions, and the session that the
// caller's credential proves). The statements then run to their end and give what they give for an
// id that nobody has. The answer still carries the id that the caller sent. An empty id names no
// session.
//
// An id with no stored row stays as it was sent. Nothing marks it as hidden, and nothing that a
// session wrote names it: once the fill of agent_sessions has ended, every session that wrote
// something has a row.
//
// It asks nothing for a caller who sees every row, and for the session itself. It costs others one
// statement, and a limited member a second one for an id that they do not see. It never asks the
// listener, so a silent one stops no read.
func (s *server) sessionToRead(ctx context.Context, session string) (string, error) {
	if session == "" {
		return "", nil
	}
	viewer, err := s.requestViewer(asof.WithoutCut(ctx))
	if err != nil {
		return "", err
	}
	return sessionReadBy(ctx, s.deps.Store.Pool, viewer, session)
}

// sessionReadBy is sessionToRead for a viewer that the caller already holds. It runs on q, so a read that opens a
// snapshot asks it there, with the viewer of that snapshot.
func sessionReadBy(ctx context.Context, q store.Queryer, viewer model.Viewer, session string) (string, error) {
	if session == "" || session == viewer.Session {
		return session, nil
	}
	ctx = asof.WithoutCut(ctx)
	seen, _, err := sessionRows(ctx, q, []string{session}, viewer)
	if err != nil {
		return "", err
	}
	if seen[session] {
		return session, nil
	}
	if !viewer.Open {
		// The session list shows a limited member no id without a row, and a person's login is one.
		stored, err := sessionIsStored(ctx, q, session)
		if err != nil {
			return "", err
		}
		if !stored {
			return session, nil
		}
	}
	return noSession, nil
}

// sessionFillEndedStatement reads the fill of agent_sessions alone. Store.KeyFillsDone also waits for every other
// table's fill, and is false again while a later repair is owed.
const sessionFillEndedStatement = `select exists (select from public.key_fills where table_name = 'agent_sessions' and done_at is not null)`

func (s *server) sessionFillEnded(ctx context.Context) (bool, error) {
	var ended bool
	if err := s.deps.System.Pool.QueryRow(ctx, sessionFillEndedStatement).Scan(&ended); err != nil {
		return false, fmt.Errorf("read whether the fill of the stored sessions has ended: %w", err)
	}
	return ended, nil
}

// seenSessions gives back each of ids that the caller of the request may name: a session with a
// stored row that the caller sees, a live session that GET /agents lists for the caller, and the
// session that the caller's credential proves. It leaves out a hidden session and an id that
// Dispatch has never seen after the same reads, so a caller that refuses both in one text shows
// nothing of the hidden one.
//
// A session that ended before agent_sessions existed has no row until the key fill makes it. So
// until that fill has ended, a caller who sees every row gets back each id. A caller from whom
// something is hidden does not: that would set such an id apart from a hidden one, and a limited
// member does not see the row that the fill makes.
//
// It costs one statement. Where ids remain after it, it costs one more for the stored copy of the
// live list, one for the fill where the caller sees every row and otherwise one for who sees those
// ids, and a call to the listener where that copy is older than routeRosterTTL. While the listener
// does not answer, such ids fail it: answer that error with writeEnvoyError. Call it with no
// transaction open.
func (s *server) seenSessions(ctx context.Context, ids []string) (map[string]bool, error) {
	ctx = asof.WithoutCut(ctx)
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	stored, err := storedSessions(ctx, s.deps.Store.Pool, ids, viewer)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range stored {
		seen[id] = true
	}
	if viewer.Session != "" && slices.Contains(ids, viewer.Session) {
		seen[viewer.Session] = true
	}
	rest := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return seen[id] })
	if len(rest) == 0 {
		return seen, nil
	}
	if viewerSeesEveryRow(viewer) {
		ended, err := s.sessionFillEnded(ctx)
		if err != nil {
			return nil, err
		}
		if !ended {
			for _, id := range rest {
				seen[id] = true
			}
			return seen, nil
		}
	}
	if s.deps.Envoy == nil {
		return seen, nil
	}
	listed, err := s.projectVisibleSessions(ctx, rest, viewer)
	if err != nil {
		return nil, err
	}
	roster, err := s.readRouteRoster(ctx)
	switch {
	case err != nil:
		return nil, err
	case !roster.answered && roster.reason == model.RouteReasonRefilling:
		return nil, &envoy.RefillingError{RetryAfter: roster.retryAfter}
	case !roster.answered:
		return nil, roster.err
	}
	for _, id := range rest {
		if _, live := roster.entries[id]; live && listed[id] {
			seen[id] = true
		}
	}
	return seen, nil
}

var everyProjectStatement = `select ` + access.EveryProjectClause("$1")

// seesEveryProject is wider than viewerSeesEveryRow, which is false for every person while a project is private.
func (s *server) seesEveryProject(ctx context.Context, viewer model.Viewer) (bool, error) {
	var every bool
	if err := s.deps.Store.Pool.QueryRow(ctx, everyProjectStatement, access.VisibilityArgument(viewer)).Scan(&every); err != nil {
		return false, fmt.Errorf("read whether the caller sees every project: %w", err)
	}
	return every, nil
}

// sessionsInList says which of ids a list that holds bare session ids shows to viewer: a session with a stored row that
// viewer sees, and viewer's own session. An id without a row shows to a viewer who sees every project, and to another
// one where GET /agents lists it for them. The rule of GET /agents alone passes every id without a row to a full
// member, and such an id can be an agent of a project that is hidden from them, whose use was not recorded
// (recordSessionUse).
//
// It costs one statement, and none for a viewer who sees every row. Where an id has no row, it costs one more that asks
// whether viewer sees every project. For a viewer who does not, it also costs the read of the stored copy of the live
// list, and a call to the listener where that copy is older than routeRosterTTL. While the listener does not answer, the
// list leaves such an id out and does not fail. Call it with no transaction open.
func (s *server) sessionsInList(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	ctx = asof.WithoutCut(ctx)
	seen, unrecorded, err := sessionRows(ctx, s.deps.Store.Pool, ids, viewer)
	if err != nil {
		return nil, err
	}
	unrecorded = slices.DeleteFunc(unrecorded, func(id string) bool { return id == viewer.Session })
	if len(unrecorded) == 0 {
		return seen, nil
	}
	if every, err := s.seesEveryProject(ctx, viewer); err != nil || every {
		return seen, err
	}
	roster := s.routeRosterOrUnknown(ctx)
	for _, id := range unrecorded {
		if _, live := roster.entries[id]; !live {
			delete(seen, id)
		}
	}
	return seen, nil
}
