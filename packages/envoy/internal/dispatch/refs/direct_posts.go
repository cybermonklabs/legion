package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// DirectPostReader is who as the readers' rule of a direct post, a comment of no issue and no
// document, knows them: whether they hold the person scope, at a browser or by a token of theirs,
// also one that proves a session, and otherwise the session they proved, "" for none. A read of such
// a post by its id, by a prefix of its id and by reference (directPostParty) each ask it.
func DirectPostReader(who model.Actor) (person bool, session string) {
	switch {
	case who.Credential.Holds(model.ScopePerson), who.Kind == "user" && who.Act.Holds(model.ScopePerson):
		return true, ""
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

// directPostParty is the party rule of the comments row alias names, which the reference reads
// apply beside the node's stored visibility, for the reader bound at person (whether it holds the
// person scope), session (the session it proved, or ”) and successorOf (the sessions whose
// successor the listener confirmed that session as, confirmedSuccessorsOf). A comment of an issue
// or a document passes it, its project's rule being the reads' own. A comment of neither is decided
// by its owner row, not by the parties its node stores: the person scope reads it; and a session
// reads it where it owns the post (direct_session_id), wrote a post of its conversation, the
// thread's head or a reply to it, or is its owner's confirmed successor.
func directPostParty(alias, person, session, successorOf string) string {
	head := `coalesce(` + alias + `.reply_to, ` + alias + `.id)`
	return `(` + alias + `.issue_key is not null or ` + alias + `.artifact_id is not null or ` + person + `::boolean
		or (` + session + `::text <> '' and (
			` + alias + `.direct_session_id = ` + session + `::text
			or ` + alias + `.direct_session_id = any(` + successorOf + `::text[])
			or exists (
				select 1 from comments party
				where (party.id = ` + head + ` or party.reply_to = ` + head + `)
				  and party.author->>'kind' = 'session' and party.author->>'id' = ` + session + `::text))))`
}
