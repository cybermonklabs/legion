package accessrule

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// SessionSeesProjectClause intersects the sight of everyone the broker tied to
// the session with the session's own project and newest recorded token list.
// A missing session row grants no private access; a public project does not
// require a token list. Read the clause as the server, not the request viewer.
func SessionSeesProjectClause(sessionExpr, projectAlias string) string {
	return fmt.Sprintf(`/* project access: SessionSeesProjectClause */ coalesce((
		(%[2]s.visibility = 'public' or exists (
			select 1 from agent_sessions credential
			where credential.id = (%[1]s)
			  and (%[2]s.key = credential.project_key or %[2]s.key = any(credential.listed_projects))))
		and not exists (
			select 1 from session_owners tied
			left join people tied_person on tied_person.email = tied.login
			where tied.session_id = (%[1]s) and not coalesce(%[3]s, false))), false)`,
		sessionExpr, projectAlias, PersonSeesProjectSQL("tied.login", "coalesce(tied_person.member_kind, 'full')", projectAlias))
}

func SightMayWithholdSQL(projectAlias string) string {
	return fmt.Sprintf(`/* project access: SightMayWithholdSQL */ (coalesce(%[1]s.visibility = 'private', false)
		or (%[1]s.key is not null and exists (
			select 1 from people limited where limited.member_kind = 'restricted'
			and not coalesce(%[2]s, false))))`,
		projectAlias, PersonSeesProjectSQL("limited.email", "limited.member_kind", projectAlias))
}

func AnySightMayWithholdSQL() string {
	return `/* project access: AnySightMayWithholdSQL */ (exists (select 1 from projects where visibility = 'private')
		or exists (select 1 from people where member_kind = 'restricted'))`
}

// SessionSight is a snapshot of the allowed (project, session) pairs. Missing
// pairs, including missing projects, do not grant access.
type SessionSight struct {
	allowed map[string]map[string]struct{}
}

func (s SessionSight) Sees(session, project string) bool {
	_, allowed := s.allowed[project][session]
	return allowed
}

var sessionSightSQL = `/* project access: ReadSessionSight */ select p.key, s.id
	from projects p cross join unnest($1::text[]) as s(id)
	where p.key = any($2::text[]) and ` + SessionSeesProjectClause("s.id", "p")

func ReadSessionSight(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sessions, projects []string) (SessionSight, error) {
	if len(sessions) == 0 || len(projects) == 0 {
		return SessionSight{}, nil
	}
	rows, err := q.Query(ctx, sessionSightSQL, sessions, projects)
	if err != nil {
		return SessionSight{}, fmt.Errorf("read which sessions see which projects: %w", err)
	}
	defer rows.Close()
	var sight SessionSight
	for rows.Next() {
		var project, session string
		if err := rows.Scan(&project, &session); err != nil {
			return SessionSight{}, fmt.Errorf("scan session project sight: %w", err)
		}
		if sight.allowed == nil {
			sight.allowed = make(map[string]map[string]struct{})
		}
		if sight.allowed[project] == nil {
			sight.allowed[project] = make(map[string]struct{})
		}
		sight.allowed[project][session] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return SessionSight{}, fmt.Errorf("read which sessions see which projects: %w", err)
	}
	return sight, nil
}
