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

// newRecordedSessionTokenCache is an empty cache of the tokens recordSessionProject wrote a
// session's row for, by session and the token's digest.
func newRecordedSessionTokenCache() *bytelru.Cache[string, string] {
	return bytelru.New[string, string](sessionProjectMemoryBytes)
}

// recordSessionProjectQuery writes the session's own row (agent_sessions) for a proven broker
// token: $1 the session, $2 the one project the token is held to (empty for none), $3 the token's
// project list as the broker answered it, $4 the person it acts for (empty for none), $5 when the
// broker minted the token (null where its answer carries no iat), $6 the token's digest. The token
// holds the session to one project where it is scoped to one named project ($2), or where it is a
// limited member's token whose list names exactly one project. project_key is set once, by the
// first such token, and never changed after.
//
// listed_projects, listed_at, listed_iat and listed_token are the newest token's. A token writes
// them where the row holds no list yet, or where its own (iat, digest) sorts after the pair that
// wrote them: the digest decides an exact tie, and decides it the same way on every server, so two
// servers that each served some of a session's tokens end at one row whatever order the tokens
// reached them in. A token whose answer carries no iat writes them only over a row with no list,
// so Dispatch guesses no order where the broker named none.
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
		insert into public.agent_sessions as a (id, project_key, listed_projects, listed_at, listed_iat, listed_token)
		select $1::text, token.project_key, $3::text[], now(), $5::timestamptz, $6::text from token
		on conflict (id) do update set project_key = coalesce(a.project_key, excluded.project_key),
			listed_projects = case when public.dispatch_session_token_is_newer(a.listed_at, a.listed_iat, a.listed_token, excluded.listed_iat, excluded.listed_token)
				then excluded.listed_projects else a.listed_projects end,
			listed_at = case when public.dispatch_session_token_is_newer(a.listed_at, a.listed_iat, a.listed_token, excluded.listed_iat, excluded.listed_token)
				then excluded.listed_at else a.listed_at end,
			listed_iat = case when public.dispatch_session_token_is_newer(a.listed_at, a.listed_iat, a.listed_token, excluded.listed_iat, excluded.listed_token)
				then excluded.listed_iat else a.listed_iat end,
			listed_token = case when public.dispatch_session_token_is_newer(a.listed_at, a.listed_iat, a.listed_token, excluded.listed_iat, excluded.listed_token)
				then excluded.listed_token else a.listed_token end
		returning a.project_key
	)
	select (select project_key from token), (select project_key from written)`

// placeBrokerSessionAfterQuery records placement only once a decoded route has accepted
// the query. The outer token decision has already spent the proof and recorded its person tie.
func (s *server) placeBrokerSessionAfterQuery(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if caller, ok := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); ok && caller.placeBrokerSession {
			s.recordSessionProject(r, caller.actor, caller.brokerMinted)
		}
		handler(w, r)
	}
}

// recordSessionProject writes the session's own row for actor, a session a proven broker token
// names (prepareBrokerTokenActor) on the request r, which the broker minted at minted (the zero time
// where its answer carries no iat): the one project the token holds the session to, and the
// token's list.
//
// A process remembers each token it wrote a session's row for, by the session and a digest of the
// token r presents, so a token's later requests write nothing; a new token writes again, whatever
// its list. Whether the write changes the list is the database's to decide: the row keeps the
// token whose (iat, digest) sorts last (recordSessionProjectQuery), so two servers that each
// served some of a session's tokens agree on the row whatever order the tokens reached them in,
// and a token the broker minted earlier that arrives late changes nothing.
//
// A read-only credential, a credential that names a cut, and a request that names as_of write
// nothing: each reads at a past time, or may not write at all, and such a read writes no table but
// the few the as-of rule admits (api/as_of_equality_test.go, asOfReadWrites). The session's next
// request on a credential that may write records it.
//
// An approve-only token writes nothing either (model.Credential.ApproveOnly). The broker mints it
// for a person's approve grant from the sign-in's session less its projects
// (cipher/oauth's grantApprove), so it names no project at all, and the broker mints a new one
// through the grant's life, each newer than the tokens that carry the session's real list. A row
// written for it would therefore list the session as a session of no project until an older
// token's list could no longer replace it, which is never. The session's project and list are its
// ordinary tokens' to write.
//
// A write that fails writes no memory, so the next request tries again: a refusal is not always
// permanent (a token can name a project before Dispatch holds its row, which the foreign key
// refuses until that project exists). The request it rides on is answered without it, and waits
// for it at most sessionProjectWriteTimeout. A token naming a project other than the one the row
// keeps is logged, and the row keeps its first.
func (s *server) recordSessionProject(r *http.Request, actor model.Actor, minted time.Time) {
	credential := actor.Credential
	if s.deps.Store == nil || credential == nil || credential.Session == "" {
		return
	}
	if credential.ReadOnly || credential.ApproveOnly || !credential.Cut.IsZero() || queryNamesAsOf(r.URL.RawQuery) {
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
	var iat *time.Time
	if !minted.IsZero() {
		iat = &minted
	}
	digest, key := "", ""
	if token, presented := ciphertoken.Presented(r); presented {
		sum := sha256.Sum256([]byte(token))
		digest = hex.EncodeToString(sum[:])
		key = credential.Session + "\x00" + digest
		if s.recordedSessionTokens != nil {
			if _, written := s.recordedSessionTokens.Get(key); written {
				return
			}
		}
	}
	writeCtx, done := context.WithTimeout(ctx, sessionProjectWriteTimeout)
	defer done()
	var held, kept *string
	if err := s.deps.Store.Pool.QueryRow(writeCtx, recordSessionProjectQuery, credential.Session, project, listed, person, iat, digest).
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
	if key != "" && s.recordedSessionTokens != nil {
		s.recordedSessionTokens.PutSize(key, "", int64(max(len(key), sessionProjectEntryBytes)))
	}
}
