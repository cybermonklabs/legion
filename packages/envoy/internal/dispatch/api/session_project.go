package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sessionProjectEntryBytes is what the memory of recorded tokens charges each entry: its key, a
// session id and a token's digest.
const sessionProjectEntryBytes = 256

// sessionProjectMemoryBytes bounds the memory of recorded tokens to about 4,096 of them, more than
// the tokens one process serves at once, so a token's later requests write nothing.
const sessionProjectMemoryBytes = 4096 * sessionProjectEntryBytes

// sessionProjectWriteTimeout bounds how long a request waits for the row to be written. The write
// is bookkeeping, not the request's work: a request holds no lock on the session's row, and the
// only other writers of it are another process's request for the same session and the key fill's
// batch, which holds a row for at most one batch (store.keyFillSettings, lock_timeout 500 ms). So
// a wait is short; where it is not, the request goes on without the row and the next request
// writes it, rather than spending the caller's lifetime on bookkeeping.
const sessionProjectWriteTimeout = 2 * time.Second

// newSessionProjectMemory is an empty memory of the tokens recordSessionProject wrote a session's
// row for, by session and the token's digest.
func newSessionProjectMemory() *bytelru.Cache[string, string] {
	return bytelru.New[string, string](sessionProjectMemoryBytes)
}

// recordSessionProjectQuery writes the session's own row (agent_sessions) for a proven broker
// token: $1 the session, $2 the one project the token is held to (empty for none), $3 the token's
// project list as the broker answered it, $4 the person it acts for (empty for none), $5 when the
// token expires (null where the broker named no expiry). The token holds the session to one
// project where it is scoped to one named project ($2), or where it is a limited member's token
// whose list names exactly one project. project_key is set once, by the first such token, and
// never changed after.
//
// listed_projects, listed_at and listed_until are the newest token's: a token writes them only
// where it expires no earlier than the token that wrote them (listed_until), or where that token
// named no expiry. The broker's answer carries no issue time, and a session's tokens of one kind
// live alike, so the token issued later expires later; a token issued earlier that reaches a
// server late, after a newer one was written by any server, changes none of them. A token that
// names no expiry writes them only over a row whose token named none either.
//
// It answers the project this token holds the session to and the project the row keeps, so a
// token that names another is logged.
const recordSessionProjectQuery = `
	with token as (
		select case
			when $2::text <> '' then $2::text
			when cardinality($3::text[]) = 1
				and exists (select 1 from public.people p where p.email = $4::text and p.member_kind = 'restricted')
				then ($3::text[])[1]
		end as project_key
	), written as (
		insert into public.agent_sessions as a (id, project_key, listed_projects, listed_at, listed_until)
		select $1::text, token.project_key, $3::text[], now(), $5::timestamptz from token
		on conflict (id) do update set project_key = coalesce(a.project_key, excluded.project_key),
			listed_projects = case when a.listed_until is null or excluded.listed_until >= a.listed_until
				then excluded.listed_projects else a.listed_projects end,
			listed_at = case when a.listed_until is null or excluded.listed_until >= a.listed_until
				then excluded.listed_at else a.listed_at end,
			listed_until = case when a.listed_until is null or excluded.listed_until >= a.listed_until
				then excluded.listed_until else a.listed_until end
		returning a.project_key
	)
	select (select project_key from token), (select project_key from written)`

// recordSessionProject writes the session's own row for actor, a session a proven broker token
// names (brokerTokenActor) on the request r, whose token expires at expires (the zero time where
// the broker named none): the one project the token holds the session to, and the token's list.
//
// A process remembers each token it wrote a session's row for, by the session and a digest of the
// token r presents, so a token's later requests write nothing; a new token writes again, whatever
// its list. Whether the write changes the list is the database's to decide: the row keeps the
// newest token's (recordSessionProjectQuery), so two processes that each wrote some of a session's
// tokens agree on the row whatever order the tokens reached them in.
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
func (s *server) recordSessionProject(r *http.Request, actor model.Actor, expires time.Time) {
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
	var until *time.Time
	if !expires.IsZero() {
		until = &expires
	}
	key := ""
	if token, presented := ciphertoken.Presented(r); presented && s.sessionProjects != nil {
		digest := sha256.Sum256([]byte(token))
		key = credential.Session + "\x00" + hex.EncodeToString(digest[:16])
		if _, written := s.sessionProjects.Get(key); written {
			return
		}
	}
	writeCtx, done := context.WithTimeout(ctx, sessionProjectWriteTimeout)
	defer done()
	var held, kept *string
	if err := s.deps.Store.Pool.QueryRow(writeCtx, recordSessionProjectQuery, credential.Session, project, listed, person, until).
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
	if key != "" {
		s.sessionProjects.PutSize(key, "", int64(max(len(key), sessionProjectEntryBytes)))
	}
}
