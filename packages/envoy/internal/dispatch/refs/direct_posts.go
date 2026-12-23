package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// directPostReader is who as the party rule of a comment of no issue and no document reads it
// (directPostParty): whether it holds the person scope - a person's browser, or a credential of
// theirs that holds it - and otherwise the session it proved, "" for none, the shared agent
// token's open viewer among them.
func directPostReader(who model.Actor) (person bool, session string) {
	switch {
	case who.Kind == "user":
		return who.Act.Holds(model.ScopePerson), ""
	case who.Kind == "session" && who.Proven:
		return false, who.ID
	}
	return false, ""
}

// confirmedSuccessorKey is the context key of the sessions whose successor the listener confirmed
// a read's proven session as (WithConfirmedSuccessorOf).
type confirmedSuccessorKey struct{}

// WithConfirmedSuccessorOf is ctx carrying owner, the session of a direct conversation whose
// successor the listener confirmed the reader's proven session as, beside any ctx carries already,
// so the party rule reads that conversation's posts to the reader (directPostParty). This package
// holds no listener: the caller asks it before the read, with no transaction open, and only for a
// reader the rule does not admit already, since the listener is read only over the network.
func WithConfirmedSuccessorOf(ctx context.Context, owner string) context.Context {
	owners := append(confirmedSuccessorsOf(ctx), owner)
	return context.WithValue(ctx, confirmedSuccessorKey{}, owners)
}

// confirmedSuccessorsOf is every owner ctx carries (WithConfirmedSuccessorOf), never nil, so the
// statement it is bound to reads an empty array where it carries none rather than a null.
func confirmedSuccessorsOf(ctx context.Context) []string {
	owners, _ := ctx.Value(confirmedSuccessorKey{}).([]string)
	return append([]string{}, owners...)
}

// directPostSightCredential is the credential a reference read holds a direct post to main's sight
// rule for (directPostSight): who's own, as access.CredentialArgument binds it, or nil for a reader
// that carries none, a read the server makes for itself, or one a route makes as a post's session
// once the sight gate has held the request's own credential to that rule.
func directPostSightCredential(who model.Actor) ([]byte, error) {
	if who.Credential == nil {
		return nil, nil
	}
	return access.CredentialArgument(who)
}

// directPostSight is main's sight rule of the comments row alias names where it is a direct post,
// a comment of no issue and no document, as the sight gate holds its read by id: access.PartyClause
// over the parties its root row gives (access.DirectPostPartiesSQL), for the viewer the SQL
// expression viewer reads, the one the credential bound at credential resolves to. A comment of an
// issue or a document passes it, its project's rule being the reads' own, and so does every comment
// for a null credential (directPostSightCredential).
func directPostSight(alias, credential, viewer string) string {
	return `(` + alias + `.issue_key is not null or ` + alias + `.artifact_id is not null or ` + credential + `::jsonb is null
		or ` + access.PartyClause(access.DirectPostPartiesSQL(alias+`.id`), viewer) + `)`
}

// directPostParty is the party rule of the comments row alias names, which the reference reads
// apply beside the node's stored visibility, for the reader bound at person (whether it holds the
// person scope), session (the session it proved, or ”) and successorOf (the sessions whose
// successor the listener confirmed that session as, confirmedSuccessorsOf). A comment of an issue
// or a document passes it, its project's rule being the reads' own. A comment of neither is decided
// by its owner row, not by the parties its node stores: the person scope reads it; a session reads
// it where it owns the post (direct_session_id), wrote a post of its conversation, the thread's
// head or a reply to it, or is its owner's confirmed successor; and a carried post to a role that
// no session owns is read by the person scope alone.
func directPostParty(alias, person, session, successorOf string) string {
	head := `coalesce(` + alias + `.reply_to, ` + alias + `.id)`
	return `(` + alias + `.issue_key is not null or ` + alias + `.artifact_id is not null or ` + person + `::boolean
		or (` + alias + `.direct_session_id is not null and ` + session + `::text <> '' and (
			` + alias + `.direct_session_id = ` + session + `::text
			or ` + alias + `.direct_session_id = any(` + successorOf + `::text[])
			or exists (
				select 1 from comments party
				where (party.id = ` + head + ` or party.reply_to = ` + head + `)
				  and party.author->>'kind' = 'session' and party.author->>'id' = ` + session + `::text))))`
}
