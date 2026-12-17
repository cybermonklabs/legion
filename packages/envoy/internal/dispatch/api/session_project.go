package api

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sessionProjectEntryBytes is what the memory of recorded sessions charges each entry: its key,
// a session id, a project key and the token's list, with room for the entry itself.
const sessionProjectEntryBytes = 256

// sessionProjectMemoryBytes bounds the memory of recorded sessions to about 4,096 of them, more
// than the sessions one process serves at once, so a session's later requests write nothing.
const sessionProjectMemoryBytes = 4096 * sessionProjectEntryBytes

// newSessionProjectMemory is an empty memory of the sessions recordSessionProject wrote.
func newSessionProjectMemory() *bytelru.Cache[string, string] {
	return bytelru.New[string, string](sessionProjectMemoryBytes)
}

// recordSessionProjectQuery writes the session's own row (agent_sessions) for a proven broker
// token: $1 the session, $2 the one project the token is held to (empty for none), $3 the token's
// project list as the broker answered it, $4 the person it acts for (empty for none). The token holds
// the session to one project where it is scoped to one named project ($2), or where it is a limited
// member's token whose list names exactly one project. project_key is set once, by the first such
// token, and never changed after; listed_projects and listed_at take each new token's list, so the
// row keeps the newest. It answers the project this token holds the session to and the project the
// row keeps, so a token that names another is logged.
const recordSessionProjectQuery = `
	with token as (
		select case
			when $2::text <> '' then $2::text
			when cardinality($3::text[]) = 1
				and exists (select 1 from public.people p where p.email = $4::text and p.member_kind = 'restricted')
				then ($3::text[])[1]
		end as project_key
	), written as (
		insert into public.agent_sessions as a (id, project_key, listed_projects, listed_at)
		select $1::text, token.project_key, $3::text[], now() from token
		on conflict (id) do update set project_key = coalesce(a.project_key, excluded.project_key),
			listed_projects = excluded.listed_projects, listed_at = excluded.listed_at
		returning a.project_key
	)
	select (select project_key from token), (select project_key from written)`

// recordSessionProject writes the session's own row for actor, a session a proven broker token
// names (brokerTokenActor): the one project its token holds it to, and its token's list. A process
// remembers each session, project and list it wrote, so a session's later requests on the same
// token write nothing; a new token with another list writes again, and its list replaces the
// row's. A write that fails is logged, and the request it rides on is answered as it would be
// without it: one Postgres refused for the row it names (a constraint, class 23, such as a project
// no project row holds) is remembered as written, since it would be refused again, and any other
// failure is remembered as nothing, so the next request tries again. A token naming a project
// other than the one the row keeps is logged, and the row keeps its first.
func (s *server) recordSessionProject(ctx context.Context, actor model.Actor) {
	credential := actor.Credential
	if s.deps.Store == nil || credential == nil || credential.Session == "" {
		return
	}
	project, person := "", ""
	if actor.Project != nil {
		project = *actor.Project
	}
	if actor.Owner != nil {
		person = *actor.Owner
	}
	listed := credential.Projects
	if listed == nil {
		listed = []string{}
	}
	key := strings.Join([]string{credential.Session, project, person, strings.Join(listed, ",")}, "\x00")
	if s.sessionProjects != nil {
		if _, written := s.sessionProjects.Get(key); written {
			return
		}
	}
	remember := func() {
		if s.sessionProjects != nil {
			s.sessionProjects.PutSize(key, "", int64(max(len(key), sessionProjectEntryBytes)))
		}
	}
	var held, kept *string
	if err := s.deps.Store.Pool.QueryRow(ctx, recordSessionProjectQuery, credential.Session, project, listed, person).
		Scan(&held, &kept); err != nil {
		if ctx.Err() != nil {
			return
		}
		slog.Warn("dispatch: the session's own project was not recorded", "session_id", credential.Session, "error", err)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, "23") {
			remember()
		}
		return
	}
	if held != nil && kept != nil && *held != *kept {
		slog.Warn("dispatch: a session's token names a project other than the one the session keeps; the session keeps its first",
			"session_id", credential.Session, "token_project", *held, "session_project", *kept)
	}
	remember()
}
