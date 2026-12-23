package recipients

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Rules are the model's rules that the arms and Statement read, since this package imports no
// package of the server: as SQL text, model.MentionSessionSQL and model.MentionAbandonedSQL,
// model.RoleRoutePattern and model.SessionRoutePattern, and model.PersonWordsEventTypesSQL; and
// model.MaxAddressBytes, the longest addressee Statement records.
type Rules struct {
	MentionSession, MentionAbandoned                        func(row string) string
	RoleRoutePattern, SessionRoutePattern, PersonWordsTypes string
	MaxAddressBytes                                         int
}

// Event is what the arms read of an event: its type, whether it notifies (events.Broker.Notify),
// its actor, its owner and its payload.
type Event struct {
	Type                 string
	Notify               bool
	ActorKind, ActorID   string
	IssueKey, ArtifactID *string
	Payload              Payload
}

// Payload holds the fields of an event's payload that the arms read, each as the outbox's lookup
// path reads it from the stored JSON: a field of another JSON type reads as absent.
type Payload struct {
	ID, AskID, ReplyTo, InReplyTo, SessionID, ArtifactID, Target string
	// AnchorArtifactID is anchor.artifact_id.
	AnchorArtifactID string
	// NamedTargets are the strings of named_targets, in their order.
	NamedTargets []string
	// PreviousClaimant is the session previous_claim.actor names, "" where a person or no one
	// held the claim.
	PreviousClaimant string
	Quiet            bool
	// Mentions is whether mentions names any mention.
	Mentions bool
}

// DecodePayload decodes an event's Payload from the JSON its insert writes. A payload that is no
// JSON object names nothing.
func DecodePayload(raw []byte) (Payload, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		if mismatch := (*json.UnmarshalTypeError)(nil); errors.As(err, &mismatch) {
			return Payload{}, nil
		}
		return Payload{}, fmt.Errorf("decode an event's payload: %w", err)
	}
	payload := Payload{
		ID:               stringOf(fields["id"]),
		AskID:            stringOf(fields["ask_id"]),
		ReplyTo:          stringOf(fields["reply_to"]),
		InReplyTo:        stringOf(fields["in_reply_to"]),
		SessionID:        stringOf(fields["session_id"]),
		ArtifactID:       stringOf(fields["artifact_id"]),
		Target:           stringOf(fields["target"]),
		AnchorArtifactID: stringOf(objectOf(fields["anchor"])["artifact_id"]),
		Quiet:            string(fields["quiet"]) == "true",
		Mentions:         len(listOf(fields["mentions"])) > 0,
	}
	for _, target := range listOf(fields["named_targets"]) {
		if value, ok := stringValue(target); ok {
			payload.NamedTargets = append(payload.NamedTargets, value)
		}
	}
	actor := objectOf(objectOf(fields["previous_claim"])["actor"])
	if stringOf(actor["kind"]) == "session" {
		payload.PreviousClaimant = stringOf(actor["id"])
	}
	return payload, nil
}

// stringValue is raw's string, and false where raw is no JSON string.
func stringValue(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

// stringOf is raw's string, or "" where raw is no JSON string.
func stringOf(raw json.RawMessage) string {
	value, _ := stringValue(raw)
	return value
}

// objectOf is raw's fields, or none where raw is no JSON object.
func objectOf(raw json.RawMessage) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

// listOf is raw's elements, or none where raw is no JSON array.
func listOf(raw json.RawMessage) []json.RawMessage {
	var elements []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &elements) != nil {
		return nil
	}
	return elements
}

// Arm is one arm of the write's statement: a row of the route table. Order is its place among the
// arms, Route its number in the table ("1", "2", "3", "4a" … "4f", "5", "6", "7"), and Select a
// select of (reason, kind, addressee, rank) that may name the statement's CTEs e and owner.
type Arm struct {
	Order  int
	Route  string
	Select string
}

// Arms answers the arms of the route table that event's type, notify, target, actor and payload
// admit, in the table's order, each value an arm reads bound through bind, which answers the
// statement's placeholder for it. Arms 1 to 4f apply only to an event that notifies and is not a
// targeted message, and arms 5 to 7 to any, as selectEventDestinations (internal/dispatch/outbox)
// applies them. The route, claimant and unrouted gates are SQL over owner, so they read the routing
// at the commit, and the leave, claim and mention rules are SQL inside each Select. A payload id
// that an arm reads as a uuid and that is no uuid adds no arm, so no stored value can fail the
// statement; a session id is no uuid and is read as text.
func Arms(event Event, rules Rules, bind func(value any) string) []Arm {
	a := &armBuilder{event: event, rules: rules, bind: bind, bound: map[string]string{}}
	targeted := (event.Type == "message.created" || event.Type == "message.answered") && event.Payload.Target != ""
	if event.Notify && !targeted {
		a.route()
		a.claimant()
		a.primaryCredits()
		a.authors()
	}
	a.followers()
	a.answerParties()
	a.previousClaimant()
	return a.arms
}

// armBuilder collects the arms one event admits. bound holds each value's placeholder, with its
// cast, so a value that several arms read is one parameter.
type armBuilder struct {
	event Event
	rules Rules
	bind  func(value any) string
	bound map[string]string
	arms  []Arm
}

func (a *armBuilder) add(order int, route string, sql string) {
	a.arms = append(a.arms, Arm{Order: order, Route: route, Select: sql})
}

// param is value's placeholder, cast to cast.
func (a *armBuilder) param(value, cast string) string {
	key := cast + ":" + value
	if placeholder, ok := a.bound[key]; ok {
		return placeholder
	}
	placeholder := a.bind(value) + "::" + cast
	a.bound[key] = placeholder
	return placeholder
}

func (a *armBuilder) text(value string) string {
	return a.param(value, "text")
}

// uuid is id's placeholder as a uuid, bound in its canonical form, and false where id is no uuid
// in any form the outbox's lookups read as one (canonicalID).
func (a *armBuilder) uuid(id string) (string, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", false
	}
	return a.param(parsed.String(), "uuid"), true
}

// routeOrder is the route arm's Order, by which Statement tells whether the route named anyone.
const routeOrder = 1

// route is arm 1: the route of the event's issue, or of its document's issue, a session row for
// session:<id> and a role row for role:<name> (addRoute). A route that does not parse writes no
// row, where the lookup path backs the event off, and neither does one whose addressee Statement
// holds past the address bound; Statement answers either for the write to name.
func (a *armBuilder) route() {
	a.add(routeOrder, "1", `
	select 'route' as reason, routed.kind, routed.addressee, 0 as rank
	from owner
	cross join lateral `+a.parsed("owner.route")+` as routed (kind, addressee)
	where routed.addressee is not null`)
}

// parsed is the two readings of the route expr names, (kind, addressee): a role's name where it
// is a role route and a session's id where it is a session route, each null otherwise, as
// model.ParseRoute reads it through the same patterns.
func (a *armBuilder) parsed(expr string) string {
	return `(values ('role', substring(` + expr + ` from ` + a.text(a.rules.RoleRoutePattern) + `)),
		('session', substring(` + expr + ` from ` + a.text(a.rules.SessionRoutePattern) + `)))`
}

// TellsClaimant reports whether an event of eventType that an actor of actorKind wrote, on an
// issue where onIssue, reaches the session that claims the issue, where a session does: a person
// wrote it, it names an issue, and its type is one of the answers, comments and messages a
// claimant is told about. The arms and the outbox's takesClaimantRoute both ask it; whether a
// session claims the issue is the claimant each reads (IssueSessionClaimantSQL).
func TellsClaimant(eventType, actorKind string, onIssue bool) bool {
	if !onIssue || actorKind != "user" {
		return false
	}
	switch eventType {
	case "ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted":
		return true
	}
	return false
}

// claims is TellsClaimant of the event.
func (a *armBuilder) claims() bool {
	return TellsClaimant(a.event.Type, a.event.ActorKind, a.event.IssueKey != nil)
}

// claimant is arm 2: the issue's session claimant, for a person's event of a type a claimant is
// told about (addClaimantRoute, takesClaimantRoute).
func (a *armBuilder) claimant() {
	if !a.claims() {
		return
	}
	a.add(2, "2", `
	select 'claimant' as reason, 'session' as kind, owner.claimant as addressee, 0 as rank
	from owner
	where owner.claimant <> ''`)
}

// TellsSpecCredits reports whether an event of eventType, that notifies where notify, on an issue
// where onIssue, reaches the sessions the issue's primary document credits, where the issue's
// routing lets it (ReachesSpecCredits): it is a comment's create, edit or delete, it notifies
// (only a person's comment does, events.Broker.Notify), and it names an issue. Arm 3 and the
// outbox's takesPrimaryAuthors both ask it.
func TellsSpecCredits(eventType string, notify, onIssue bool) bool {
	return notify && onIssue && (eventType == "comment.created" || eventType == "comment.edited" || eventType == "comment.deleted")
}

// primaryCredits is arm 3: the sessions the issue's primary document credits, for an event
// TellsSpecCredits admits on an issue with no route and no session claimant
// (addPrimaryDocumentAuthors, ReachesSpecCredits), less the actor and the leavers of the event's
// thread. The routing gate reads owner alone in a subquery, which Postgres runs once as a
// one-time filter before the credits read and so skips that read for a routed or claimed issue,
// as the outbox's takesPrimaryAuthors skips its lookup; beside the read in a join, the order of
// the two would be the planner's.
func (a *armBuilder) primaryCredits() {
	if !TellsSpecCredits(a.event.Type, a.event.Notify, a.event.IssueKey != nil) {
		return
	}
	const credit = "credited.session_id"
	const routing = "(select owner.claimant = '' and coalesce(owner.route, '') = '' from owner)"
	conditions := a.stays(a.notActor([]string{routing}, credit), credit)
	a.add(3, "3", `
	select 'credit' as reason, 'session' as kind, `+credit+` as addressee, credited.rank
	from `+numbered(PrimaryDocumentAuthors("array["+a.text(*a.event.IssueKey)+"]"), "key, session_id")+` as credited`+
		where(conditions))
}

// authors is the one of arms 4a to 4f that the event's type and payload take (addAuthorRoutes).
func (a *armBuilder) authors() {
	p := a.event.Payload
	switch a.event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		switch {
		case p.AskID != "":
			// An ask's thread reaches the ask's followers (arm 5).
		case p.ReplyTo != "":
			a.threadMembers()
		default:
			a.documentCredits()
		}
	case "comment.resolved", "comment.reopened":
		a.rootAuthor()
	case "message.created", "message.answered", "message.edited", "message.deleted":
		a.repliedAuthor()
	case "subscription.removed", "ask.follower_added", "ask.follower_removed",
		"thread.follower_added", "thread.follower_removed":
		a.namedSession()
	case "artifact.human_edited":
		a.editedDocument()
	}
}

// threadMembers is arm 4a: the sessions a reply reaches by its thread (Recipients), in its order,
// a writer or a follower of the thread as an author and a credit of its document alone as a
// credit; less the actor, the leavers of the thread and, where the claimant's rule holds, the
// credits, each of the last two unless a mention of the comment keeps it.
func (a *armBuilder) threadMembers() {
	thread, ok := a.uuid(a.event.Payload.ReplyTo)
	if !ok {
		return
	}
	const member = "reached.session_id"
	conditions := a.stays(a.notActor(nil, member), member)
	if a.claims() {
		conditions = append(conditions, "(reached.how <> '"+HowDocument+"' or owner.claimant = ''"+a.orMentioned(member)+")")
	}
	a.add(4, "4a", `
	select case when reached.how = '`+HowDocument+`' then 'credit' else 'author' end as reason,
	       'session' as kind, `+member+` as addressee, reached.rank
	from owner
	cross join `+numbered(Recipients("array["+thread+"]"), "key, session_id, how")+` as reached`+
		where(conditions))
}

// documentCredits is arm 4b: the sessions the commented document credits (commentedDocument), for
// a comment that heads a thread; less the actor, the leavers of the thread the comment heads and,
// where the claimant's rule holds, every credit, each of the last two unless a mention of the
// comment keeps it.
func (a *armBuilder) documentCredits() {
	document := a.event.Payload.AnchorArtifactID
	if document == "" && a.event.ArtifactID != nil {
		document = *a.event.ArtifactID
	}
	if document == "" {
		return
	}
	artifact, ok := a.uuid(document)
	if !ok {
		return
	}
	const credit = "credited.session_id"
	conditions := a.stays(a.notActor(nil, credit), credit)
	if a.claims() {
		conditions = append(conditions, "(owner.claimant = ''"+a.orMentioned(credit)+")")
	}
	a.add(5, "4b", `
	select 'credit' as reason, 'session' as kind, `+credit+` as addressee, credited.rank
	from owner
	cross join `+numbered(DocumentSessionAuthors("array["+artifact+"]"), "key, session_id")+` as credited`+
		where(conditions))
}

// rootAuthor is arm 4c: the session that wrote the root of the resolved or reopened comment's
// thread, unless it is the actor or left the thread.
func (a *armBuilder) rootAuthor() {
	if a.event.Payload.ID == "" {
		return
	}
	comment, ok := a.uuid(a.event.Payload.ID)
	if !ok {
		return
	}
	const author = "coalesce(root.author->>'id', '')"
	conditions := a.stays(a.notActor([]string{"root.author->>'kind' = 'session'"}, author), author)
	a.add(6, "4c", `
	select 'author' as reason, 'session' as kind, `+author+` as addressee, 0 as rank
	from (`+RootCommentAuthors("array["+comment+"]")+`) as root (start, author)`+
		where(conditions))
}

// repliedAuthor is arm 4d: the session that wrote the message a message replies to, unless it is
// the actor.
func (a *armBuilder) repliedAuthor() {
	if a.event.Payload.InReplyTo == "" {
		return
	}
	message, ok := a.uuid(a.event.Payload.InReplyTo)
	if !ok {
		return
	}
	const author = "coalesce(replied.author->>'id', '')"
	conditions := a.notActor([]string{"replied.author->>'kind' = 'session'"}, author)
	a.add(7, "4d", `
	select 'author' as reason, 'session' as kind, `+author+` as addressee, 0 as rank
	from (`+MessageAuthors("array["+message+"]")+`) as replied (id, author)`+
		where(conditions))
}

// namedSession is arm 4e: the session the payload's session_id names, unless it is the actor.
func (a *armBuilder) namedSession() {
	session := a.event.Payload.SessionID
	if session == "" || a.isActor(session) {
		return
	}
	a.add(8, "4e", `
	select 'author' as reason, 'session' as kind, `+a.text(session)+` as addressee, 0 as rank`)
}

// editedDocument is arm 4f: the sessions the document a person's edit notice names credits, less
// the actor.
func (a *armBuilder) editedDocument() {
	if a.event.Payload.ArtifactID == "" {
		return
	}
	artifact, ok := a.uuid(a.event.Payload.ArtifactID)
	if !ok {
		return
	}
	const credit = "edited.session_id"
	a.add(9, "4f", `
	select 'credit' as reason, 'session' as kind, `+credit+` as addressee, edited.rank
	from `+numbered(DocumentSessionAuthors("array["+artifact+"]"), "key, session_id")+` as edited`+
		where(a.notActor(nil, credit)))
}

// followers is arm 5: the followers of the ask the event is on, in follow order, less the actor
// (addFollowerRoutes). A quiet ask.edited or ask.resolved reaches none.
func (a *armBuilder) followers() {
	p := a.event.Payload
	var ask string
	switch a.event.Type {
	case "ask.edited", "ask.resolved":
		if !p.Quiet {
			ask = p.ID
		}
	case "ask.answered", "ask.handed_back":
		ask = p.ID
	case "comment.created", "comment.resolved", "comment.reopened", "comment.edited", "comment.deleted":
		ask = p.AskID
	}
	if ask == "" {
		return
	}
	id, ok := a.uuid(ask)
	if !ok {
		return
	}
	const follower = "followed.session_id"
	a.add(10, "5", `
	select 'follower' as reason, 'session' as kind, `+follower+` as addressee, followed.rank
	from `+numbered(Followers("array["+id+"]"), "ask_id, session_id")+` as followed`+
		where(a.notActor(nil, follower)))
}

// answerParties is arm 6: each session and role an answer's named_targets names, in its order; an
// entry that does not parse names nobody (addAnswerParties).
func (a *armBuilder) answerParties() {
	if a.event.Type != "ask.answered" || len(a.event.Payload.NamedTargets) == 0 {
		return
	}
	a.add(11, "6", `
	select 'answer-party' as reason, party.kind, party.addressee, named.rank
	from unnest(`+a.bind(a.event.Payload.NamedTargets)+`::text[]) with ordinality as named (target, rank)
	cross join lateral `+a.parsed("named.target")+` as party (kind, addressee)
	where party.addressee is not null`)
}

// previousClaimant is arm 7: the session whose claim an issue's claim or release ended, unless it
// is the actor (addPreviousClaimant).
func (a *armBuilder) previousClaimant() {
	session := a.event.Payload.PreviousClaimant
	if (a.event.Type != "issue.claimed" && a.event.Type != "issue.released") || session == "" || a.isActor(session) {
		return
	}
	a.add(12, "7", `
	select 'previous-claimant' as reason, 'session' as kind, `+a.text(session)+` as addressee, 0 as rank`)
}

// isActor is whether session is the event's actor, as model.Actor.SameAs compares a session.
func (a *armBuilder) isActor(session string) bool {
	return a.event.ActorKind == "session" && a.event.ActorID == session
}

// notActor adds to conditions that the session column names is not the event's actor
// (recipientFilter).
func (a *armBuilder) notActor(conditions []string, column string) []string {
	if a.event.ActorKind != "session" {
		return conditions
	}
	return append(conditions, column+" <> "+a.text(a.event.ActorID))
}

// EventThread is the comment thread an event of eventType with payload p is in, for the read of
// who left it (Leaves): a reply's ReplyTo, else the event's own comment, ID, for its edit, delete,
// resolution or reopening. An event in an ask's thread (AskID) names none, since an ask's thread
// is its followers', and so does a new comment that heads a thread, which nobody can have left
// yet. The arms and the outbox's eventThread both read it.
func EventThread(eventType string, p Payload) string {
	switch {
	case p.AskID != "":
		return ""
	case p.ReplyTo != "":
		return p.ReplyTo
	}
	switch eventType {
	case "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened":
		return p.ID
	}
	return ""
}

// stays adds to conditions that the session column names has not left the event's thread
// (Leaves), unless a mention of the comment keeps it (threadLeave.keeps). A thread that is no uuid
// names no comment, so nobody left it.
func (a *armBuilder) stays(conditions []string, column string) []string {
	thread := EventThread(a.event.Type, a.event.Payload)
	if thread == "" {
		return conditions
	}
	id, ok := a.uuid(thread)
	if !ok {
		return conditions
	}
	return append(conditions, "(not exists (select 1 from ("+Leaves("array["+id+"]")+") as gone (key, session_id)"+
		" where gone.session_id = "+column+")"+a.orMentioned(column)+")")
}

// orMentioned is " or " and the mention rule over the session column names, or "" where the event
// has none (mentionDecidesCopy, failedMentionsOf): a comment.created keeps a session its
// comment_mentions name, and a comment.edited one that a mention the edit adds names (added_at is
// the transaction's now()) or whose mention of the comment has an attempt that failed by the commit,
// read as the outbox reads a failed attempt (mentionDeliveryQuery). Either needs a payload that
// names a mention.
func (a *armBuilder) orMentioned(column string) string {
	if !a.event.Payload.Mentions || (a.event.Type != "comment.created" && a.event.Type != "comment.edited") {
		return ""
	}
	comment, ok := a.uuid(a.event.Payload.ID)
	if !ok {
		return ""
	}
	named := "exists (select 1 from comment_mentions m where m.comment_id = " + comment + " and m.target = 'session:' || " + column
	if a.event.Type == "comment.created" {
		return " or " + named + ")"
	}
	return " or " + named + " and m.added_at = now())" +
		" or exists (select 1 from comment_deliveries d where d.comment_id = " + comment +
		" and " + a.rules.MentionSession("d") + " = " + column +
		" and (d.state = 'failed' or (d.state = 'pending' and " + a.rules.MentionAbandoned("d") + ")))"
}

// numbered selects read's rows, named columns, with each one's place in read's own order as rank:
// a subquery with an order by is planned on its own, and an unordered window over it numbers its
// rows as they come.
func numbered(read, columns string) string {
	return "(select row_number() over () as rank, answered.* from (" + read + ") as answered (" + columns + "))"
}

// where is a where clause of every condition, or "" for none.
func where(conditions []string) string {
	if len(conditions) == 0 {
		return ""
	}
	return "\n\twhere " + strings.Join(conditions, " and ")
}
