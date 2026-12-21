package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/listenerwire"
)

var sessionOutsideProjectRefusal = apicode.Refusal{Condition: apicode.SessionCannotSeeProject, Code: apicode.SessionOutsideProject}

func sessionOutsideProject(session, project, action string) error {
	return errorf(apicode.SessionOutsideProject, "session %s cannot see project %s, so it cannot %s", session, project, action)
}

func (s *server) sessionOwnerProject(ctx context.Context, db queryer, own owner) (string, bool, error) {
	switch {
	case own.IssueKey != nil:
		return issueProject(ctx, db, *own.IssueKey)
	case own.ArtifactID != nil:
		return artifactProject(ctx, db, *own.ArtifactID)
	case own.ProjectKey != nil:
		return scanProjectKey(db.QueryRow(ctx, `select key, visibility = 'private' from projects where key = $1`, *own.ProjectKey))
	default:
		return "", false, nil
	}
}

func (s *server) refuseSessionOutsideIssue(ctx context.Context, key, session, action string) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	project, _, err := issueProject(ctx, pool, key)
	if err != nil {
		return err
	}
	return s.refuseSessionsOutsideProject(ctx, []string{session}, project, action)
}

func (s *server) refuseSessionsOutsideProject(ctx context.Context, sessions []string, project, action string) error {
	if project == "" || len(sessions) == 0 || !projectSeen(ctx)(project) {
		return nil
	}
	if s.deps.System == nil {
		return errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	sight, err := accessrule.ReadSessionSight(ctx, s.deps.System.Pool, sessions, []string{project})
	if err != nil {
		return err
	}
	q, err := s.readyPool()
	if err != nil {
		return err
	}
	return refuseKnownOutsideSession(ctx, q, sight, sessions, project, action)
}

// The inherited session is known only after the parent has been read in the
// request transaction. Its own sight must not be computed from the request's
// filtered project or session-owner rows.
func refuseSessionOutsideProjectIn(ctx context.Context, tx pgx.Tx, session, project, action string) error {
	if project == "" || !projectSeen(ctx)(project) {
		return nil
	}
	sessions := []string{session}
	var sight accessrule.SessionSight
	if err := store.AsOwner(ctx, tx, store.OwnerMessageRecipientSight, func(tx pgx.Tx) error {
		var err error
		sight, err = accessrule.ReadSessionSight(ctx, tx, sessions, []string{project})
		return err
	}); err != nil {
		return err
	}
	return refuseKnownOutsideSession(ctx, tx, sight, sessions, project, action)
}

// Refusing a write only when the hidden session exists would reveal that it
// exists. Check known sessions through the writer's own read, not the system pool.
func refuseKnownOutsideSession(ctx context.Context, q queryer, sight accessrule.SessionSight, sessions []string, project, action string) error {
	var denied []string
	for _, session := range sessions {
		if !sight.Sees(session, project) {
			denied = append(denied, session)
		}
	}
	if len(denied) <= len(sessions) {
		return nil
	}
	viewer, viewed := viewerFrom(ctx)
	if !viewed {
		return sessionOutsideProject(denied[0], project, action)
	}
	rows, err := q.Query(ctx, `select id, coalesce(project_key, '') from agent_sessions where id = any($1::text[])`, denied)
	if err != nil {
		return err
	}
	defer rows.Close()
	sees := projectSeen(ctx)
	for rows.Next() {
		var session, home string
		if err := rows.Scan(&session, &home); err != nil {
			return err
		}
		if session == viewer.Session || home != "" && sees(home) || home == "" && viewer.Open {
			return sessionOutsideProject(session, project, action)
		}
	}
	return rows.Err()
}

func sightTargets(targets []string) []string {
	var sessions []string
	for _, target := range targets {
		if route, err := model.ParseRoute(target); err == nil && route.Kind == "session" && !slices.Contains(sessions, route.ID) {
			sessions = append(sessions, route.ID)
		}
	}
	return sessions
}

const unreadDeliverySight = "could not read the recipient's project access: "

func (s *server) postDeliverySight(ctx context.Context, post listenerwire.DispatchPost, session *string) (bool, string) {
	if post.ID == "" {
		return false, ""
	}
	if s.deps.System == nil {
		return false, unreadDeliverySight + "database unavailable"
	}
	db := s.deps.System.Pool
	var project string
	var private bool
	var err error
	switch post.Kind {
	case listenerwire.DispatchPostComment:
		project, private, err = commentProject(ctx, db, post.ID)
	case listenerwire.DispatchPostMessage:
		project, private, err = messageProject(ctx, db, post.ID)
	}
	if err != nil {
		return false, unreadDeliverySight + err.Error()
	}
	if project == "" {
		return false, ""
	}
	var limited bool
	if !private {
		if err := db.QueryRow(ctx, `select `+accessrule.SightMayWithholdSQL("p")+` from projects p where p.key = $1`, project).Scan(&limited); err != nil {
			return false, unreadDeliverySight + err.Error()
		}
		if !limited {
			return false, ""
		}
	}
	if session == nil {
		return true, ""
	}
	sight, err := accessrule.ReadSessionSight(ctx, db, []string{*session}, []string{project})
	if err != nil {
		return true, unreadDeliverySight + err.Error()
	}
	if !sight.Sees(*session, project) {
		return true, "the recipient cannot see the item's project"
	}
	return true, ""
}
