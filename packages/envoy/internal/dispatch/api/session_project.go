package api

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sessionProjectEntryBytes is what the memory of recorded sessions charges each entry: its key, a
// session id, and its value, the state that session's row was last written with.
const sessionProjectEntryBytes = 256

// sessionProjectMemoryBytes bounds the memory of recorded sessions to about 4,096 of them, more
// than the sessions one process serves at once, so a session's later requests on one token write
// nothing.
const sessionProjectMemoryBytes = 4096 * sessionProjectEntryBytes

// sessionProjectWriteTimeout bounds how long a request waits for the row to be written. The write
// is bookkeeping, not the request's work: a request holds no lock on the session's row, and the
// only other writers of it are another process's request for the same session and the key fill's
// batch, which holds a row for at most one batch (store.keyFillSettings, lock_timeout 500 ms). So
// a wait is short; where it is not, the request goes on without the row and the next request
// writes it, rather than spending the caller's lifetime on bookkeeping.
const sessionProjectWriteTimeout = 2 * time.Second

// newSessionProjectMemory is an empty memory of the sessions recordSessionProject wrote, by
// session: the value is the state the row was last written with, so a token that writes another
// state writes again, and one that writes the state the row holds does not.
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
// names (brokerTokenActor) on the request r: the one project its token holds it to, and its
// token's list. A process remembers, for each session, the state it last wrote that session's row
// with, so a request on the same token writes nothing, and a token whose project or list differs
// from that state writes again, whether its list is wider or narrower than the one before.
//
// A read-only credential, a credential that names a cut, and a request that names as_of write
// nothing: each reads at a past time, or may not write at all, and such a read writes no table but
// the few the as-of rule admits (api/as_of_equality_test.go, asOfReadWrites). The session's next
// request on a credential that may write records it.
//
// A write that fails writes no memory, so the next request tries again: a refusal is not always
// permanent (a token can name a project before Dispatch holds its row, which the foreign key
// refuses until that project exists). The request it rides on is answered without it, and waits
// for it at most sessionProjectWriteTimeout. A token naming a project other than the one the row
// keeps is logged, and the row keeps its first.
func (s *server) recordSessionProject(r *http.Request, actor model.Actor) {
	credential := actor.Credential
	if s.deps.Store == nil || credential == nil || credential.Session == "" {
		return
	}
	if credential.ReadOnly || !credential.Cut.IsZero() || queryNamesAsOf(r.URL.RawQuery) {
		return
	}
	ctx := r.Context()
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
	state := strings.Join([]string{project, person, strings.Join(listed, "\x00")}, "\x01")
	if s.sessionProjects != nil {
		if written, held := s.sessionProjects.Get(credential.Session); held && written == state {
			return
		}
	}
	writeCtx, done := context.WithTimeout(ctx, sessionProjectWriteTimeout)
	defer done()
	var held, kept *string
	if err := s.deps.Store.Pool.QueryRow(writeCtx, recordSessionProjectQuery, credential.Session, project, listed, person).
		Scan(&held, &kept); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the session's own project was not recorded; the next request writes it",
				"session_id", credential.Session, "error", err)
		}
		return
	}
	if held != nil && kept != nil && *held != *kept {
		slog.Warn("dispatch: a session's token names a project other than the one the session keeps; the session keeps its first",
			"session_id", credential.Session, "token_project", *held, "session_project", *kept)
	}
	if s.sessionProjects != nil {
		// The memory holds one entry per session, so the state a later token writes replaces the
		// one before: bytelru keeps the value a key already holds (Cache.PutSize), so the entry is
		// removed first. A token that changes a session's state is rare, and nothing else reads
		// this memory.
		s.sessionProjects.DeleteFunc(func(session string) bool { return session == credential.Session })
		s.sessionProjects.PutSize(credential.Session, state, int64(max(len(credential.Session)+len(state), sessionProjectEntryBytes)))
	}
}
