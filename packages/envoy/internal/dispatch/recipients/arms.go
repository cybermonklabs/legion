package recipients

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Rules are the rules of model that the arms and Statement read, since this package imports no
// package of the server: as SQL text, model.MentionSessionSQL, whether a delivery reads one of
// model.DeliveryTakenStatesSQL, model.RoleRoutePattern and model.SessionRoutePattern,
// model.PersonWordsSQL, which Statement writes as person_words, and the rows of asks' followers,
// which asks/followrows selects.
// events.StaticRecipientsRules is the one value every caller passes. Arms and Statement refuse
// Rules that leave any of them out, since a statement built from them would record no row, or the
// wrong rows, and say nothing.
type Rules struct {
	MentionSession, MentionTaken, PersonWords func(row string) string
	RoleRoutePattern, SessionRoutePattern     string
	AskFollowers                              string
}

func (r Rules) complete() error {
	var missing []string
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"MentionSession", r.MentionSession != nil},
		{"MentionTaken", r.MentionTaken != nil},
		{"RoleRoutePattern", r.RoleRoutePattern != ""},
		{"SessionRoutePattern", r.SessionRoutePattern != ""},
		{"PersonWords", r.PersonWords != nil},
		{"AskFollowers", r.AskFollowers != ""},
	} {
		if !field.set {
			missing = append(missing, field.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("recipients: the rules leave out %s", strings.Join(missing, ", "))
	}
	return nil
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

// Payload holds the fields of an event's payload that the arms read, each from the JSON that the
// event's insert stores: a field of another JSON type reads as absent.
type Payload struct {
	ID, AskID, ReplyTo, InReplyTo, SessionID, ArtifactID, Target string
	PreviousSessionID                                            string
	// AnchorArtifactID is anchor.artifact_id.
	AnchorArtifactID string
	// NamedTargets are the strings of named_targets, in their order.
	NamedTargets []string
	// PreviousClaimant is the session previous_claim.actor names, "" where a person or no one
	// held the claim.
	PreviousClaimant string
	Quiet            bool
	Pending          bool
	// Mentions is whether mentions names any mention.
	Mentions        bool
	Under, AskedOf  string
	WithdrawsAnswer bool
	// NodeAuthors are the sessions that wrote the nodes a node.changed names, in the order of nodes
	// and each once: model.Actor.ActingSession of each node's author. The author of a question or a
	// post that the write moved is none of them (model.ChangedNode.MovesPost).
	NodeAuthors []string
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
		ID:                stringOf(fields["id"]),
		AskID:             stringOf(fields["ask_id"]),
		ReplyTo:           stringOf(fields["reply_to"]),
		InReplyTo:         stringOf(fields["in_reply_to"]),
		SessionID:         stringOf(fields["session_id"]),
		PreviousSessionID: stringOf(fields["previous_session_id"]),
		ArtifactID:        stringOf(fields["artifact_id"]),
		Target:            stringOf(fields["target"]),
		AnchorArtifactID:  stringOf(objectOf(fields["anchor"])["artifact_id"]),
		Quiet:             string(fields["quiet"]) == "true",
		Pending:           string(fields["pending"]) == "true",
		Mentions:          len(listOf(fields["mentions"])) > 0,
		Under:             stringOf(fields["under"]),
		AskedOf:           stringOf(fields["asked_of"]),
		WithdrawsAnswer:   len(objectOf(fields["withdrawn_answer"])) != 0,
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
	for _, listed := range listOf(fields["nodes"]) {
		node := objectOf(listed)
		if movesPost(node) {
			continue
		}
		if author := actingSession(objectOf(node["author"])); author != "" && !slices.Contains(payload.NodeAuthors, author) {
			payload.NodeAuthors = append(payload.NodeAuthors, author)
		}
	}
	return payload, nil
}

// movesPost is model.ChangedNode.MovesPost of a node as the payload stores it.
func movesPost(node map[string]json.RawMessage) bool {
	kind := stringOf(node["kind"])
	return (kind == "ask" || kind == "comment") && stringOf(node["act"]) == "moved"
}

func actingSession(actor map[string]json.RawMessage) string {
	if stringOf(actor["kind"]) == "session" {
		return stringOf(actor["id"])
	}
	return stringOf(objectOf(actor["act"])["session"])
}

func stringValue(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func stringOf(raw json.RawMessage) string {
	value, _ := stringValue(raw)
	return value
}

func objectOf(raw json.RawMessage) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

func listOf(raw json.RawMessage) []json.RawMessage {
	var elements []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &elements) != nil {
		return nil
	}
	return elements
}

// Arm is one arm of the write's statement: a row of the route table. Order is its place among the
// arms, Route its number in the table ("1", "2", "3", "4a" … "4g", "5", "6", "7", "8", "9", "10"), and Select a
// select of (reason, kind, addressee, rank) that may name the statement's CTEs e and owner. Where
// Follows is set, Select also answers follows: whether the addressee is of the comment's thread
// and has not left it. Where Undecided is set, Select answers undecided last: whether nothing but an
// earlier mention of the edited comment, which no attempt has brought to the addressee yet, makes the
// edit go there.
type Arm struct {
	Order              int
	Route              string
	Select             string
	Follows, Undecided bool
}

// Arms answers the arms of the route table that event's type, notify, target, actor and payload
// admit, in the table's order, each value an arm reads bound through bind, which answers the
// statement's placeholder for it. A controller feed takes arm 8 alone, its project's controller
// role, whether it notifies or not. Of every other event, arms 1 to 4g apply only to one that
// notifies and is not a targeted message, and arms 5 to 7, 9 and 10 to any, as eventDestinations
// (internal/dispatch/outbox) applies them. The route, claimant and unrouted gates are SQL over
// owner, so they read the routing at the commit, as arm 8 reads the event's project there, and
// the leave, claim and mention rules are SQL inside each Select. A take-back, an ask.opened that
// withdraws an answer, reaches in arms 1, 2, 5 and 6 everyone the answer it takes back reached
// there too, read from that answer's event (WithdrawnAnswers, AnswerReached) at the commit, after
// whom each arm names now. A payload id that an arm reads as a uuid and that is no uuid adds no
// arm, so no stored value can fail the statement; a session id is no uuid and is read as text. It
// refuses rules that leave a rule out.
func Arms(event Event, rules Rules, bind func(value any) string) ([]Arm, error) {
	if err := rules.complete(); err != nil {
		return nil, err
	}
	a := &armBuilder{event: event, rules: rules, bind: bind, bound: map[string]string{}}
	if event.Type == controllerFeed {
		a.controller()
		return a.arms, nil
	}
	targeted := (event.Type == "message.created" || event.Type == "message.answered") && event.Payload.Target != ""
	if event.Notify && !targeted {
		a.route()
		a.claimant()
		a.primaryCredits()
		a.authors()
	}
	a.requestedSession()
	a.followers()
	a.answerParties()
	a.previousClaimant()
	a.checkInSessions()
	return a.arms, nil
}

// MayAdmitArm reports whether an event of eventType that notifies where notify can admit an arm
// whatever its payload holds: arms 1 to 4g need it to notify, arms 5 to 7 apply only to the types
// of an ask, a comment and a claim change, arm 8 to a controller feed, arm 9 to an unsubscribe
// request and arm 10 to a check-in change. Arms admits no arm for any other quiet event.
func MayAdmitArm(eventType string, notify bool) bool {
	if notify {
		return true
	}
	switch eventType {
	case "ask.edited", "ask.resolved", "ask.answered", "ask.handed_back", "ask.opened",
		"comment.created", "comment.resolved", "comment.reopened", "comment.edited", "comment.deleted",
		"issue.claimed", "issue.released", unsubscribeRequest, controllerFeed, "check_in.changed":
		return true
	}
	return false
}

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

func (a *armBuilder) addCredits(order int, route, credit, undecided, from string) {
	columns := "'credit' as reason, 'session' as kind, " + credit + " as addressee, credited.rank"
	if undecided != "" {
		columns += ", " + undecided + " as undecided"
	}
	a.arms = append(a.arms, Arm{Order: order, Route: route, Undecided: undecided != "", Select: `
	select ` + columns + `
	from ` + from})
}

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

func (a *armBuilder) uuid(id string) (string, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", false
	}
	return a.param(parsed.String(), "uuid"), true
}

const (
	routeOrder    = 1
	claimantOrder = 2
)

// route is arm 1: the issue's route at the commit, at rank 0, and for a take-back every route the
// answer it takes back was recorded reaching (answerReached), after it in that answer's order.
func (a *armBuilder) route() {
	a.add(routeOrder, "1", `
	select 'route' as reason, routed.kind, routed.addressee, 0 as rank
	from owner
	cross join lateral `+a.parsed("owner.route")+` as routed (kind, addressee)
	where routed.addressee is not null`+a.answerReached("route", nil))
}

// takesBack reports whether the event is a take-back: an ask.opened that withdraws an answer.
func (a *armBuilder) takesBack() bool {
	return a.event.Type == "ask.opened" && a.event.Payload.WithdrawsAnswer
}

// withdrawnAnswer is the select of the row of the answer the take-back takes back
// (WithdrawnAnswers), as withdrawn (take_back, answered, named_targets).
func withdrawnAnswer() string {
	return `(` + WithdrawnAnswers("array[(select id from e)]") + `) as withdrawn (take_back, answered, named_targets)`
}

// answerRows is the select of the rows of reason that the answer the take-back takes back was
// recorded reaching (AnswerReached), as (reason, kind, addressee, rank), held to conditions. A
// take-back goes wherever its answer went, whoever routes, claims or follows now. rank is twice
// the row's place there, and one more for a session's row, so that a role's row comes before the
// row of the session its copy reached, which has the same place, as the outbox's lookup orders
// them (kind, then addressee): the rows of one place are one role and that session at most.
func answerRows(reason string, conditions []string) string {
	return `
	select reached.reason, reached.kind, reached.addressee,
	       reached.place * 2 + case when reached.kind = 'session' then 1 else 0 end
	from ` + withdrawnAnswer() + `
	cross join lateral (` + AnswerReached("withdrawn.answered") + `) as reached (kind, addressee, reason, place)` +
		where(append([]string{"reached.reason = '" + reason + "'"}, conditions...))
}

// answerReached is, for a take-back, a union all of its answer's rows of reason (answerRows), each
// ranked by its place there, after an arm's own rows at rank 0; for any other event it is "".
func (a *armBuilder) answerReached(reason string, conditions []string) string {
	if !a.takesBack() {
		return ""
	}
	return "\n\tunion all" + answerRows(reason, conditions)
}

func (a *armBuilder) parsed(expr string) string {
	return `(values ('role', substring(` + expr + ` from ` + a.text(a.rules.RoleRoutePattern) + `)),
		('session', substring(` + expr + ` from ` + a.text(a.rules.SessionRoutePattern) + `)))`
}

// TellsClaimant reports whether event reaches the session that claims its issue, where a session
// does: a person wrote it, it names an issue, and it is one of the answers, comments and messages a
// claimant is told about, a change of the issue's requirements and checks that notifies, or a
// question to the issue's agents, which is one written under a node of the issue's conversation
// tree that asks no person. Whether a session claims the issue is the claimant each reads
// (IssueSessionClaimantSQL).
func TellsClaimant(event Event) bool {
	if event.IssueKey == nil || event.ActorKind != "user" {
		return false
	}
	switch event.Type {
	case "ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted":
		return true
	case "ask.opened":
		return event.Payload.WithdrawsAnswer || asksAgents(event)
	case nodeChanged:
		return event.Notify
	}
	return false
}

func asksAgents(event Event) bool {
	return event.Type == "ask.opened" && !event.Payload.WithdrawsAnswer && event.ActorKind == "user" &&
		event.Payload.Under != "" && event.Payload.AskedOf == ""
}

func (a *armBuilder) claims() bool {
	return TellsClaimant(a.event)
}

// claimant is arm 2: the session that claims the issue at the commit, at rank 0, and for a
// take-back every claimant the answer it takes back was recorded reaching (answerReached).
func (a *armBuilder) claimant() {
	if !a.claims() {
		return
	}
	a.add(claimantOrder, "2", `
	select 'claimant' as reason, 'session' as kind, owner.claimant as addressee, 0 as rank
	from owner
	where owner.claimant <> ''`+a.answerReached("claimant", []string{"reached.kind = 'session'"}))
}

// TellsSpecCredits reports whether event reaches the sessions its issue's primary document credits,
// and whether it does so only where the issue's routing lets it (ReachesSpecCredits). Only an event
// that names an issue and notifies does, which an agent's comment does not (events.Broker.Notify). A
// comment's create, edit or delete and a question to the issue's agents (TellsClaimant) do where the
// routing lets them, and a change of the issue's requirements and checks does whatever the routing is.
func TellsSpecCredits(event Event) (tells, unrouted bool) {
	if !event.Notify || event.IssueKey == nil {
		return false, false
	}
	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		return true, true
	case nodeChanged:
		return true, false
	}
	asks := asksAgents(event)
	return asks, asks
}

// The routing gate reads owner alone in a subquery, which Postgres runs once as a
// one-time filter before the credits read and so skips that read for a routed or claimed issue,
// as the outbox's takesPrimaryAuthors skips its lookup; beside the read in a join, the order of
// the two would be the planner's.
func (a *armBuilder) primaryCredits() {
	tells, unrouted := TellsSpecCredits(a.event)
	if !tells {
		return
	}
	const credit = "credited.session_id"
	var routing []string
	if unrouted {
		routing = []string{"(select owner.claimant = '' and coalesce(owner.route, '') = '' from owner)"}
	}
	conditions := a.stays(a.notActor(routing, credit), credit)
	a.addCredits(3, "3", credit, a.undecided(credit),
		numbered(PrimaryDocumentAuthors("array["+a.text(*a.event.IssueKey)+"]"), "key, session_id")+` as credited`+
			where(conditions))
}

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
	case nodeChanged:
		a.changedNodeAuthors()
	}
}

func (a *armBuilder) threadMembers() {
	thread, ok := a.uuid(a.event.Payload.ReplyTo)
	if !ok {
		return
	}
	const member = "reached.session_id"
	conditions := a.stays(a.notActor(nil, member), member)
	var leftOut []string
	if a.claims() {
		conditions = append(conditions, "(reached.how <> '"+HowDocument+"' or owner.claimant = ''"+a.orMentioned(member)+")")
		leftOut = append(leftOut, "(reached.how = '"+HowDocument+"' and owner.claimant <> '')")
	}
	follows := "reached.how <> '" + HowDocument + "'"
	if a.orMentioned(member) != "" {
		follows += " and not " + a.left(member)
	}
	columns := follows + " as follows"
	undecided := a.undecided(member, leftOut...)
	if undecided != "" {
		columns += ", " + undecided + " as undecided"
	}
	a.arms = append(a.arms, Arm{Order: 4, Route: "4a", Follows: true, Undecided: undecided != "", Select: `
	select case when reached.how = '` + HowDocument + `' then 'credit' else 'author' end as reason,
	       'session' as kind, ` + member + ` as addressee, reached.rank, ` + columns + `
	from owner
	cross join ` + numbered(Recipients("array["+thread+"]"), "key, session_id, how") + ` as reached` +
		where(conditions)})
}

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
	var leftOut []string
	if a.claims() {
		conditions = append(conditions, "(owner.claimant = ''"+a.orMentioned(credit)+")")
		leftOut = append(leftOut, "owner.claimant <> ''")
	}
	a.addCredits(5, "4b", credit, a.undecided(credit, leftOut...), `owner
	cross join `+numbered(DocumentSessionAuthors("array["+artifact+"]"), "key, session_id")+` as credited`+
		where(conditions))
}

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

func (a *armBuilder) namedSession() {
	session := a.event.Payload.SessionID
	if session == "" || a.isActor(session) {
		return
	}
	a.add(8, "4e", `
	select 'author' as reason, 'session' as kind, `+a.text(session)+` as addressee, 0 as rank`)
}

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

func (a *armBuilder) changedNodeAuthors() {
	if len(a.event.Payload.NodeAuthors) == 0 {
		return
	}
	const author = "changed.session_id"
	a.add(10, "4g", `
	select 'author' as reason, 'session' as kind, `+author+` as addressee, changed.rank
	from unnest(`+a.bind(a.event.Payload.NodeAuthors)+`::text[]) with ordinality as changed (session_id, rank)`+
		where(a.notActor(nil, author)))
}

func (a *armBuilder) requestedSession() {
	session := a.event.Payload.SessionID
	if a.event.Type != unsubscribeRequest || a.event.Payload.Pending || session == "" {
		return
	}
	a.add(11, "9", `
select 'author' as reason, 'session' as kind, `+a.text(session)+` as addressee, 0 as rank`)
}

func (a *armBuilder) checkInSessions() {
	current, previous := a.event.Payload.SessionID, a.event.Payload.PreviousSessionID
	if a.event.Type != "check_in.changed" || current == "" && previous == "" {
		return
	}
	a.add(16, "10", `
	select 'check-in-change' as reason, 'session' as kind, named.session_id as addressee, named.rank
	from unnest(`+a.bind([]string{current, previous})+`::text[]) with ordinality as named (session_id, rank)
	where named.session_id <> ''`)
}

// followers is arm 5: the ask's followers at the commit, in the order they followed it, and after
// them, for a take-back, every follower the answer it takes back was recorded reaching
// (answerReached), in that answer's order, whether or not it follows the ask now. The event's own
// actor is left out of both.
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
	case "ask.opened":
		if p.WithdrawsAnswer {
			ask = p.ID
		}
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
	followed := numbered(Followers(a.rules.AskFollowers, "array["+id+"]"), "ask_id, session_id")
	if !a.takesBack() {
		a.add(12, "5", `
	select 'follower' as reason, 'session' as kind, `+follower+` as addressee, followed.rank
	from `+followed+` as followed`+
			where(a.notActor(nil, follower)))
		return
	}
	a.add(12, "5", `
	select 'follower' as reason, 'session' as kind, `+follower+` as addressee,
	       row_number() over (order by followed.part, followed.rank) as rank
	from (
		select 0, held.rank, held.session_id from `+followed+` as held
		union all
		select 1, reached.rank, reached.addressee from (`+answerRows("follower", []string{"reached.kind = 'session'"})+`
		) as reached (reason, kind, addressee, rank)
	) as followed (part, rank, session_id)`+
		where(a.notActor(nil, follower)))
}

// answerParties is arm 6: each agent and role that an answer's text names (its named_targets), and
// for a take-back, each that the text of the answer it takes back named (WithdrawnAnswers), in
// their order, and after them each session that a role among those parties was recorded reaching
// with that answer (answerRows, AnswerReached), whoever holds the role now.
func (a *armBuilder) answerParties() {
	if a.takesBack() {
		a.add(13, "6", `
	select 'answer-party' as reason, party.kind, party.addressee, row_number() over (order by party.part, party.rank) as rank
	from (
		select 0, named.rank, parsed.kind, parsed.addressee
		from `+withdrawnAnswer()+`
		cross join unnest(withdrawn.named_targets) with ordinality as named (target, rank)
		cross join lateral `+a.parsed("named.target")+` as parsed (kind, addressee)
		where parsed.addressee is not null
		union all
		select 1, reached.rank, reached.kind, reached.addressee from (`+answerRows("answer-party", nil)+`
		) as reached (reason, kind, addressee, rank)
	) as party (part, rank, kind, addressee)`)
		return
	}
	if a.event.Type != "ask.answered" || len(a.event.Payload.NamedTargets) == 0 {
		return
	}
	a.add(13, "6", `
	select 'answer-party' as reason, party.kind, party.addressee, named.rank
	from unnest(`+a.bind(a.event.Payload.NamedTargets)+`::text[]) with ordinality as named (target, rank)
	cross join lateral `+a.parsed("named.target")+` as party (kind, addressee)
	where party.addressee is not null`)
}

func (a *armBuilder) previousClaimant() {
	session := a.event.Payload.PreviousClaimant
	if (a.event.Type != "issue.claimed" && a.event.Type != "issue.released") || session == "" || a.isActor(session) {
		return
	}
	a.add(14, "7", `
	select 'previous-claimant' as reason, 'session' as kind, `+a.text(session)+` as addressee, 0 as rank`)
}

const controllerFeed = "controller.feed"

const unsubscribeRequest = "subscription.remove_requested"

const nodeChanged = "node.changed"

func (a *armBuilder) controller() {
	prefix, suffix, _ := strings.Cut(contracts.ControllerRoleToken("\x00"), "\x00")
	a.add(15, "8", `
	select 'controller' as reason, 'role' as kind,
	       `+a.text(prefix)+` || lower(owner.project collate "C") || `+a.text(suffix)+` as addressee, 0 as rank
	from owner`)
}

func (a *armBuilder) isActor(session string) bool {
	return a.event.ActorKind == "session" && a.event.ActorID == session
}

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
// yet.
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

func (a *armBuilder) stays(conditions []string, column string) []string {
	left := a.left(column)
	if left == "" {
		return conditions
	}
	return append(conditions, "(not "+left+a.orMentioned(column)+")")
}

func (a *armBuilder) left(column string) string {
	id, ok := a.uuid(EventThread(a.event.Type, a.event.Payload))
	if !ok {
		return ""
	}
	return "exists (select 1 from (" + Leaves("array["+id+"]") + ") as gone (key, session_id)" +
		" where gone.session_id = " + column + ")"
}

func (a *armBuilder) mentioningComment() (string, bool) {
	if !a.event.Payload.Mentions || (a.event.Type != "comment.created" && a.event.Type != "comment.edited") {
		return "", false
	}
	return a.uuid(a.event.Payload.ID)
}

func (a *armBuilder) orMentioned(column string) string {
	comment, ok := a.mentioningComment()
	switch {
	case !ok:
		return ""
	case a.event.Type == "comment.created":
		return " or " + named(comment, column, "")
	}
	return " or " + editAdds(comment, column) + " or (" + a.attempted(comment, column, "d.state in ('failed', 'pending')") +
		" and not " + a.attempted(comment, column, a.rules.MentionTaken("d")) + ")"
}

func (a *armBuilder) undecided(column string, leftOut ...string) string {
	if a.event.Type != "comment.edited" {
		return ""
	}
	if left := a.left(column); left != "" {
		leftOut = append(leftOut, left)
	}
	if len(leftOut) == 0 {
		return ""
	}
	comment, ok := a.mentioningComment()
	if !ok {
		return ""
	}
	return "((" + strings.Join(leftOut, " or ") + ") and not " + editAdds(comment, column) + ")"
}

func editAdds(comment, column string) string {
	return named(comment, column, " and m.added_at = now()")
}

func named(comment, column, condition string) string {
	return "exists (select 1 from comment_mentions m where m.comment_id = " + comment + " and m.target = 'session:' || " + column + condition + ")"
}

func (a *armBuilder) attempted(comment, column, condition string) string {
	return "exists (select 1 from comment_deliveries d where d.comment_id = " + comment +
		" and " + a.rules.MentionSession("d") + " = " + column + " and " + condition + ")"
}

// numbered selects read's rows, named columns, with each one's place in read's own order as rank:
// a subquery with an order by is planned on its own, and an unordered window over it numbers its
// rows as they come.
func numbered(read, columns string) string {
	return "(select row_number() over () as rank, answered.* from (" + read + ") as answered (" + columns + "))"
}

func where(conditions []string) string {
	if len(conditions) == 0 {
		return ""
	}
	return "\n\twhere " + strings.Join(conditions, " and ")
}
