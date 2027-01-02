package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func confirmedSuccessorsOf(ctx context.Context) []string {
	owners, _ := ctx.Value(confirmedSuccessorKey{}).([]string)
	return append([]string{}, owners...)
}

func directPostParty(alias, person, session, successorOf string) string {
	head := `case when ` + alias + `.reply_to is null then ` + alias + `.id else ` + alias + `.reply_to end`
	return `(` + alias + `.issue_key is not null or ` + alias + `.artifact_id is not null or ` + person + `::boolean
		or (` + session + `::text <> '' and (
			` + alias + `.direct_session_id = ` + session + `::text
			or ` + alias + `.direct_session_id = any(` + successorOf + `::text[])
			or exists (
				select 1 from comments party
				where (party.id = ` + head + ` or party.reply_to = ` + head + `)
				  and party.author->>'kind' = 'session' and party.author->>'id' = ` + session + `::text))))`
}

// DirectPostPartySQL passes a comment of an issue or a document, and a direct post to a person and to a session in its conversation, as
// DirectPostReader knows the two. It knows no session that took another's place.
func DirectPostPartySQL(alias, person, session string) string {
	return directPostParty(alias, person, session, `'{}'`)
}

func directPost(id string) string {
	return `coalesce((select direct_post.issue_key is null and direct_post.artifact_id is null
		from comments direct_post where direct_post.id = ` + id + `), false)`
}

// DirectPostSource is the SQL condition that the source of a stored link, named by kindExpr and
// idExpr, is a direct post, held as a comment or as the message with the comment's id. Such a
// source counts as no reference of what it names. Its links are stored all the same, as what the
// post itself names, and an older server that runs beside this one stores them too, so each
// statement that lists or counts the sources of a target asks this, or its caller drops the post.
//
// The post's id is a subquery of its own. Under a row rule Postgres looks a comment up by a value it
// already holds, and reads every comment for an id that it computes in the same condition.
func DirectPostSource(kindExpr, idExpr string) string {
	return `(case when ` + kindExpr + ` in ('` + string(ItemComment) + `', '` + string(ItemMessage) + `') then ` +
		directPost(`(select `+store.CanonicalUUID(idExpr)+`)`) + ` else false end)`
}

func directPostsAmong(ids string) string {
	return `select direct_post.id from comments direct_post
		where direct_post.id = any(array(` + ids + `)) and direct_post.issue_key is null and direct_post.artifact_id is null`
}
