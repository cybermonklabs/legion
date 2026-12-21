package refs

import "github.com/sjawhar/envoy/internal/dispatch/model"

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

// directPostParty is the party rule of the comments row alias names, which the reference reads
// apply beside the node's stored visibility, for the reader bound at person (whether it holds the
// person scope) and session (the session it proved, or ”). A comment of an issue or a document
// passes it, its project's rule being the reads' own. A comment of neither is decided by its owner
// row, not by the parties its node stores: the person scope reads it; a session reads it where it
// owns the post (direct_session_id) or wrote a post of its conversation, the thread's head or a
// reply to it; and a carried post to a role that no session owns is read by the person scope
// alone.
func directPostParty(alias, person, session string) string {
	head := `coalesce(` + alias + `.reply_to, ` + alias + `.id)`
	return `(` + alias + `.issue_key is not null or ` + alias + `.artifact_id is not null or ` + person + `::boolean
		or (` + alias + `.direct_session_id is not null and ` + session + `::text <> '' and (
			` + alias + `.direct_session_id = ` + session + `::text or exists (
				select 1 from comments party
				where (party.id = ` + head + ` or party.reply_to = ` + head + `)
				  and party.author->>'kind' = 'session' and party.author->>'id' = ` + session + `::text))))`
}
