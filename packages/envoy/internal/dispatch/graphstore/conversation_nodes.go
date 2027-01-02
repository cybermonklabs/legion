package graphstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// KindRequirement and KindCheck are the kinds of the spec nodes a conversation writes (POST
// /api/v2/issues/{key}/node-operations): a node of either is its own supertag, project-visible, in
// its issue's project, and proposed, settled or gone. Its text, rank and check fields are value
// tuples; it stands under its source by part_of, names its issue by of_issue, which never moves,
// a check names each requirement it serves by serves, and a requirement names each further node of
// its issue that informed it by informed_by.
const (
	KindRequirement = "requirement"
	KindCheck       = "check"
)

// KindSupersession is the kind of the mark that supersedes a branch of an issue's conversation. It is
// written and stored as a requirement is, but with no text and no place: it stands under its head, an
// ask or a comment of its issue, by part_of. AttributeOf is a value tuple of it, OfAnswer
// where the head is the ask's answer and not the ask. Settled says that a person agreed to it. The rows
// it takes, and whether it holds with no agreement, are computed where the conversation is read
// (issuetree) and stored nowhere.
const (
	KindSupersession = "supersession"
	AttributeOf      = "of"
	OfAnswer         = "answer"
)

// TupleOfIssue, TupleServes and TupleInformedBy are the tuples only a node of these kinds
// carries: the issue it belongs to, a requirement a check serves, and each further node of the
// issue that informed a requirement beside its source. AttributePlace is the place a write named for a node
// of the conversation tree among its siblings (SiblingPlaceSQL): a requirement, a check, an ask or a
// comment written with after. It is not the rank value an earlier release wrote on each
// requirement and check in the order of a write's ops: no read takes that value, so such a node
// stands at the time it was made, as a node written with no after does, also where a process of
// that release writes it while a newer one serves.
const (
	TupleOfIssue    = "of_issue"
	TupleServes     = "serves"
	TupleInformedBy = "informed_by"
	AttributePlace  = "place"
)

// IsConversationKind reports whether kind is a requirement, a check or a supersession: the kinds
// whose every write the rules of this file hold.
func IsConversationKind(kind string) bool {
	return kind == KindRequirement || kind == KindCheck || kind == KindSupersession
}

// MaySettleConversationNode reports whether a writer makes a requirement's or a check's state as
// a person's own act: its request's credential holds approve, which a signed-in browser's does
// (model.Scopes). A writer with no credential, as a stored actor is read back, holds none.
func MaySettleConversationNode(writer model.Actor) bool {
	return writer.Credential.Holds(model.ScopeApprove)
}

// ActedWithApprove reports whether a stored writer, as a tuple records it, wrote as a person whose
// act held approve: a person (kind user) whose recorded act holds it (model.ActorAct.Holds), so a
// person at the browser, who records no act, did, and an agent's session never did.
func ActedWithApprove(who model.Actor) bool {
	return who.Kind == "user" && who.Act.Holds(model.ScopeApprove)
}

// ConversationHeld is what the store holds of a requirement or a check: its state, its author, the
// issue of_issue names, the state it held before it went gone (the newest state tuple that is not
// gone), who wrote its newest state, and whether it was ever settled (a state tuple of it names
// settled).
type ConversationHeld struct {
	Kind, ID, State, Issue, BeforeGone string
	Author, StatedBy                   model.Actor
	WasSettled                         bool
}

// RestoresTo is the state a restore of a gone node brings back: the state it held before the
// delete, proposed where the store holds none.
func (h ConversationHeld) RestoresTo() string {
	if h.BeforeGone == StateSettled {
		return StateSettled
	}
	return StateProposed
}

// ConversationPermissionError refuses a state a writer may not give a requirement or a check:
// From is "" for a node the write creates.
type ConversationPermissionError struct{ Kind, ID, From, To string }

func (e *ConversationPermissionError) Error() string {
	if e.From == "" {
		return fmt.Sprintf("this credential may not write the %s %s %s: only a credential that holds approve writes one settled", e.Kind, e.ID, e.To)
	}
	return fmt.Sprintf("this credential may not move the %s %s from %s to %s: a credential that holds approve settles, unsettles, "+
		"deletes and restores any of them, and another only deletes a proposal it wrote itself that was never settled, and restores what it deleted", e.Kind, e.ID, e.From, e.To)
}

// ConversationMoveError refuses a state no write gives a requirement or a check from the one it
// holds: From is "" for a node the store does not hold.
type ConversationMoveError struct{ Kind, ID, From, To string }

func (e *ConversationMoveError) Error() string {
	if e.From == "" {
		return fmt.Sprintf("the store holds no %s %s, so no write moves it to %s", e.Kind, e.ID, e.To)
	}
	return fmt.Sprintf("the %s %s is %s, and no write moves it to %s", e.Kind, e.ID, e.From, e.To)
}

// ConversationLinkError refuses a part_of or a serves from a node IsConversationKind names to a node
// it may not name. A supersession's part_of names its head, an ask or a comment of its issue. Any
// other part_of names a source, an ask a person answered, a person's comment, an agent's that a
// person replied to, a constraint every reader of the issue sees, or, for a check, a requirement of
// the issue; a serves names a requirement of the issue that is not gone. A comment on the text of one
// of the issue's documents, or in a thread that starts there,
// is judged by the same rule as any other comment of the issue.
//
// ToID is empty where the write names no source and not every reader of the issue sees the one that the node stands under.
type ConversationLinkError struct{ Kind, ID, Link, ToKind, ToID string }

func (e *ConversationLinkError) Error() string {
	if e.Link == TupleServes {
		return fmt.Sprintf("the check %s may serve only a requirement of its issue that is not gone, and %s/%s is none", e.ID, e.ToKind, e.ToID)
	}
	if e.Kind == KindSupersession {
		return fmt.Sprintf("a supersession needs as under an ask or a comment of its own issue that every reader "+
			"of the issue sees, and %s is none; a deleted comment does not count", e.source())
	}
	return fmt.Sprintf("the %s %s needs a source of its own issue, and %s is none: an ask a person answered, a person's comment, "+
		"on a document's text or not, an agent's comment a person replied to, a constraint every reader "+
		"of the issue sees, or for a check a requirement it serves; a deleted comment does not count",
		e.Kind, e.ID, e.source())
}

func (e *ConversationLinkError) source() string {
	if e.ToID == "" {
		return "the one it stands under"
	}
	return e.ToKind + "/" + e.ToID
}

var conversationHeldSQL = `
	select key.kind, key.id, held.state, held.made_by,
	       (select o.to_id from graph_tuples o
	        where o.from_kind = key.kind and o.from_id = key.id and o.kind = '` + TupleOfIssue + `'
	          and o.to_kind = '` + KindIssue + `' and o.asserted
	        order by o.seq desc limit 1),
	       (select s.to_id from graph_tuples s
	        where s.from_kind = key.kind and s.from_id = key.id and s.kind = '` + AttributeState + `'
	          and s.to_kind = '` + KindValue + `' and s.to_id <> '` + StateGone + `'
	        order by s.seq desc limit 1),
	       (select ` + store.TupleWriterSQL("s") + ` from graph_tuples s
	        where s.from_kind = key.kind and s.from_id = key.id and s.kind = '` + AttributeState + `'
	          and s.to_kind = '` + KindValue + `'
	        order by s.seq desc limit 1),
	       coalesce((select bool_or(s.to_id = '` + StateSettled + `') from graph_tuples s
	        where s.from_kind = key.kind and s.from_id = key.id and s.kind = '` + AttributeState + `'
	          and s.to_kind = '` + KindValue + `'), false)
	from unnest($1::text[], $2::text[]) with ordinality as key(kind, id, position)
	join graph_nodes held on held.kind = key.kind and held.id = key.id
	order by key.position`

func scanConversationHeld(rows pgx.Rows) (map[[2]string]ConversationHeld, error) {
	held := map[[2]string]ConversationHeld{}
	for rows.Next() {
		var node ConversationHeld
		var author, statedBy []byte
		var issue, before *string
		if err := rows.Scan(&node.Kind, &node.ID, &node.State, &author, &issue, &before, &statedBy, &node.WasSettled); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(author, &node.Author); err != nil {
			return nil, fmt.Errorf("decode the author of %s/%s: %w", node.Kind, node.ID, err)
		}
		if statedBy != nil {
			if err := json.Unmarshal(statedBy, &node.StatedBy); err != nil {
				return nil, fmt.Errorf("decode the writer of the state of %s/%s: %w", node.Kind, node.ID, err)
			}
		}
		if issue != nil {
			node.Issue = *issue
		}
		if before != nil {
			node.BeforeGone = *before
		}
		held[[2]string{node.Kind, node.ID}] = node
	}
	return held, rows.Err()
}

// ReadConversationNode reads what the store holds of the requirement or check kind/id, and false
// where it holds no node of it.
func ReadConversationNode(ctx context.Context, q store.Queryer, kind, id string) (ConversationHeld, bool, error) {
	rows, err := q.Query(ctx, conversationHeldSQL, []string{kind}, []string{id})
	if err != nil {
		return ConversationHeld{}, false, fmt.Errorf("read the %s %s: %w", kind, id, err)
	}
	defer rows.Close()
	held, err := scanConversationHeld(rows)
	if err != nil {
		return ConversationHeld{}, false, fmt.Errorf("read the %s %s: %w", kind, id, err)
	}
	node, found := held[[2]string{kind, id}]
	return node, found, nil
}

// ConversationStateRefusal is the refusal of a write by writer that moves the requirement or
// check held to state to, changing its text, fields, place or serves where content is true; held
// is nil for a node the write creates. A change of informed_by alone is no content: it notes where
// the words came from and leaves the words a person settled. It is the one rule of these two kinds'
// states: the store's writer holds every write to it, and a route that answers before it writes
// asks it too. A writer without approve deletes only a node it wrote itself that was never
// settled, and restores only such a node whose delete it wrote. Itself is one author, kind and id
// acting through one session that its credential proved on both acts, or, with no proved session,
// through one token, or, with neither, one person at the browser on both acts: a token never undoes
// what its person did there, nor the person at the browser what a token or an agent did.
func ConversationStateRefusal(kind, id string, held *ConversationHeld, to string, writer model.Actor, content bool) error {
	approve := MaySettleConversationNode(writer)
	permission := func(from string) error { return &ConversationPermissionError{Kind: kind, ID: id, From: from, To: to} }
	if held == nil {
		switch {
		case to == StateProposed:
			return nil
		case to == StateSettled && approve:
			return nil
		case to == StateSettled:
			return permission("")
		}
		return &ConversationMoveError{Kind: kind, ID: id, To: to}
	}
	from := held.State
	own := sameWriter(held.Author, writer)
	move := &ConversationMoveError{Kind: kind, ID: id, From: from, To: to}
	switch {
	case from == to && to == StateGone && content:
		return move
	case from == to && to == StateSettled && content && !approve:
		return permission(from)
	case from == to:
		return nil
	case from == StateGone && to != held.RestoresTo():
		return move
	case from == StateGone && (approve || to == StateProposed && own && sameWriter(held.StatedBy, writer)):
		return nil
	case from == StateGone:
		return permission(from)
	case to == StateSettled && from == StateProposed, to == StateProposed && from == StateSettled && !content:
		if approve {
			return nil
		}
		return permission(from)
	case to == StateProposed && from == StateSettled:
		return nil
	case to == StateGone && (from == StateProposed || from == StateSettled):
		if approve || from == StateProposed && own && !held.WasSettled {
			return nil
		}
		return permission(from)
	}
	return move
}

func sameWriter(written, writer model.Actor) bool {
	if !SameAuthor(written, writer) || written.Kind != writer.Kind || written.ID != writer.ID {
		return false
	}
	acted, acting := actingWriter(written), actingWriter(writer)
	if acted == "" && acting == "" {
		return written.Kind == "user" && written.ID != "" && actsForNobody(written) && actsForNobody(writer)
	}
	return acted == acting
}

func actsForNobody(actor model.Actor) bool {
	return actor.Act == nil || reflect.DeepEqual(*actor.Act, model.ActorAct{})
}

func actingWriter(actor model.Actor) string {
	switch act := actor.Act; {
	case act != nil && act.Session != "" && act.SessionProven:
		return "session " + act.Session
	case act != nil && act.TokenID != "":
		return "token " + act.TokenID
	case actor.Kind == "session" && actor.Proven && actor.ID != "":
		return "session " + actor.ID
	}
	return ""
}

type conversationChange struct {
	kind, id string
	node     *Node
	writer   model.Actor
	content  bool
}

type conversationLink struct {
	kind, id, link, toKind, toID, issue string
}

var conversationSourceKinds = map[string][]string{
	KindRequirement:  {KindAsk, KindComment, KindMessage, KindConstraint},
	KindCheck:        {KindAsk, KindComment, KindMessage, KindConstraint, KindRequirement},
	KindSupersession: {KindAsk, KindComment, KindMessage},
}

func planConversationRules(nodes []Node, tuples []Tuple) ([]conversationChange, []conversationLink, error) {
	var changes []conversationChange
	at := map[[2]string]int{}
	change := func(kind, id string, writer model.Actor) *conversationChange {
		key := [2]string{kind, id}
		index, held := at[key]
		if !held {
			index = len(changes)
			at[key] = index
			changes = append(changes, conversationChange{kind: kind, id: id, writer: writer})
		}
		return &changes[index]
	}
	for index := range nodes {
		if node := &nodes[index]; IsConversationKind(node.Type.Kind()) {
			if node.Type.Supertag() != node.Type.Kind() {
				return nil, nil, fmt.Errorf("the %s %s carries the supertag %q: a requirement or a check is its own supertag", node.Type.Kind(), node.ID, node.Type.Supertag())
			}
			held := change(node.Type.Kind(), node.ID, node.MadeBy)
			held.node, held.writer = node, node.MadeBy
		}
	}
	issues := map[[2]string]string{}
	for index := range tuples {
		tuple := &tuples[index]
		if !IsConversationKind(tuple.FromKind) {
			continue
		}
		held := change(tuple.FromKind, tuple.FromID, tuple.Who)
		switch tuple.Name() {
		case TupleAuthoredBy, TupleInformedBy:
		case TupleOfIssue:
			if tuple.ToKind != KindIssue || !tuple.Asserted {
				return nil, nil, fmt.Errorf("the %s %s names its issue once, by an of_issue to an issue", tuple.FromKind, tuple.FromID)
			}
			issues[[2]string{tuple.FromKind, tuple.FromID}] = tuple.ToID
		case AttributeState:
			if !restatesSettled(held.node, tuple) {
				return nil, nil, fmt.Errorf("the %s %s takes no state tuple from its writer but one naming settled beside its own node "+
					"settled by the same writer, who holds approve: the store states every other state from the node the write holds, "+
					"so the node and its tuples never disagree", tuple.FromKind, tuple.FromID)
			}
		case AttributeVisibility, AttributeProject, AttributeParties:
			return nil, nil, fmt.Errorf("the %s %s takes no %s tuple from its writer: the store states it from the node the write holds, "+
				"so the node and its tuples never disagree", tuple.FromKind, tuple.FromID, tuple.Name())
		default:
			held.content = true
		}
	}
	var links []conversationLink
	for index := range tuples {
		tuple := &tuples[index]
		if !IsConversationKind(tuple.FromKind) || !tuple.Asserted || tuple.Name() != TuplePartOf && tuple.Name() != TupleServes {
			continue
		}
		link := conversationLink{
			kind: tuple.FromKind, id: tuple.FromID, link: tuple.Name(), toKind: tuple.ToKind, toID: tuple.ToID,
			issue: issues[[2]string{tuple.FromKind, tuple.FromID}],
		}
		refused := &ConversationLinkError{Kind: link.kind, ID: link.id, Link: link.link, ToKind: link.toKind, ToID: link.toID}
		switch {
		case link.link == TupleServes && (link.kind != KindCheck || link.toKind != KindRequirement):
			return nil, nil, refused
		case link.link == TuplePartOf && !slices.Contains(conversationSourceKinds[link.kind], link.toKind):
			return nil, nil, refused
		case uuid.Validate(link.toID) != nil:
			return nil, nil, refused
		}
		links = append(links, link)
	}
	return changes, links, nil
}

func restatesSettled(node *Node, tuple *Tuple) bool {
	return node != nil && !node.Restates && node.State == StateSettled && tuple.Asserted && tuple.ToKind == KindValue &&
		tuple.ToID == StateSettled && MaySettleConversationNode(node.MadeBy) &&
		reflect.DeepEqual(tuple.Who.Recorded(), node.MadeBy.Recorded())
}

func queueConversationRules(b *store.WriteBatch, nodes []Node, tuples []Tuple) ([]conversationChange, bool) {
	changes, links, err := planConversationRules(nodes, tuples)
	if err != nil {
		queueRefusal(b, err)
		return nil, false
	}
	if len(changes) > 0 {
		kinds, ids := conversationKeys(changes)
		const what = "read the requirements and checks the write changes"
		store.QueueAsOwner(b, store.OwnerJudgesGraphWrites, func(b *store.WriteBatch) {
			b.Queue(what, conversationHeldSQL, kinds, ids).Query(func(rows pgx.Rows) error {
				held, err := scanConversationHeld(rows)
				if err != nil {
					return fmt.Errorf("%s: %w", what, err)
				}
				return judgeConversationChanges(changes, held)
			})
		})
	}
	if len(links) > 0 {
		queueConversationLinks(b, links)
	}
	queueConversationRestored(b, changes, links)
	return changes, true
}

func conversationKeys(changes []conversationChange) (kinds, ids []string) {
	kinds, ids = make([]string, len(changes)), make([]string, len(changes))
	for index, change := range changes {
		kinds[index], ids[index] = change.kind, change.id
	}
	return kinds, ids
}

func judgeConversationChanges(changes []conversationChange, held map[[2]string]ConversationHeld) error {
	for _, change := range changes {
		stored, found := held[[2]string{change.kind, change.id}]
		var from *ConversationHeld
		if found {
			from = &stored
		}
		if change.node != nil {
			to := storedState(stored.State, change.node.State, change.node.Restates)
			if err := ConversationStateRefusal(change.kind, change.id, from, to, change.writer, change.content); err != nil {
				return err
			}
			continue
		}
		if !found {
			return &ConversationMoveError{Kind: change.kind, ID: change.id, To: StateProposed}
		}
		if err := ConversationStateRefusal(change.kind, change.id, from, stored.State, change.writer, change.content); err != nil {
			return err
		}
	}
	return nil
}

// ConversationShapeError refuses a write that leaves a requirement or a check naming other than
// one issue by of_issue, in a project other than its issue's, or, while it is not gone, standing
// under other than one node by part_of. It is a fault of the writer's own code, never of a
// caller's input: no route makes such a write, so a route answers it as a server error.
type ConversationShapeError struct {
	Kind, ID              string
	Parts, Issues         int
	Project, IssueProject string
}

func (e *ConversationShapeError) Error() string {
	return fmt.Sprintf("the write leaves the %s %s under %d nodes by %s, naming %d issues by %s, in the project %q while its issue is in %q: "+
		"one that is not gone stands under one node, and each names the one issue it was written on and is in that issue's project",
		e.Kind, e.ID, e.Parts, TuplePartOf, e.Issues, TupleOfIssue, e.Project, e.IssueProject)
}

var conversationShapeSQL = `
	select key.kind, key.id, parts.count, issued.count, coalesce(held.project_key, ''), coalesce(issue.project_key, '')
	from unnest($1::text[], $2::text[]) with ordinality as key(kind, id, position)
	join graph_nodes held on held.kind = key.kind and held.id = key.id
	cross join lateral (
		select count(*) filter (where placed.asserted) as count from (
			` + CurrentTupleRead(`t.to_kind, t.to_id`, `t.asserted`,
	`t.from_kind = key.kind and t.from_id = key.id and t.kind = '`+TuplePartOf+`' and t.to_kind <> '`+KindValue+`'`) + `
		) placed
	) parts
	cross join lateral (
		select count(*) filter (where named.asserted) as count, max(named.to_id) filter (where named.asserted) as key from (
			` + CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
	`t.from_kind = key.kind and t.from_id = key.id and t.kind = '`+TupleOfIssue+`'`) + `
		) named
	) issued
	left join issues issue on issue.key = issued.key
	where issued.count <> 1 or held.state <> '` + StateGone + `' and parts.count <> 1
	   or held.project_key is distinct from issue.project_key
	order by key.position
	limit 1`

func queueConversationShape(b *store.WriteBatch, changes []conversationChange) {
	if len(changes) == 0 {
		return
	}
	kinds, ids := conversationKeys(changes)
	const what = "read the parent, the issue and the project of each requirement and check the write changes"
	store.QueueAsOwner(b, store.OwnerJudgesGraphWrites, func(b *store.WriteBatch) {
		b.Queue(what, conversationShapeSQL, kinds, ids).QueryRow(func(row pgx.Row) error {
			var refused ConversationShapeError
			switch err := row.Scan(&refused.Kind, &refused.ID, &refused.Parts, &refused.Issues, &refused.Project, &refused.IssueProject); {
			case errors.Is(err, pgx.ErrNoRows):
				return nil
			case err != nil:
				return fmt.Errorf("%s: %w", what, err)
			}
			return &refused
		})
	})
}

// CheckUnservedError refuses a write that leaves a check that is not gone standing under a
// requirement it does not serve: a check stands under a requirement only one it serves. Requirement is empty where not every
// reader of the check's project sees it.
type CheckUnservedError struct{ ID, Requirement string }

func (e *CheckUnservedError) Error() string {
	requirement := "a requirement"
	if e.Requirement != "" {
		requirement = "the requirement " + e.Requirement
	}
	return fmt.Sprintf("the check %s stands under %s, which it does not serve: "+
		"a check stands under a requirement only one it serves", e.ID, requirement)
}

// ChecksServingNothingError refuses a write that leaves checks of Issue that are not gone serving
// no requirement that is not gone, Checks their ids in id order: a requirement goes gone only
// beside the checks that serve it alone, and such a check comes back only beside a requirement it
// serves. Withheld says that there are more, which not every reader of the issue sees.
type ChecksServingNothingError struct {
	Issue    string
	Checks   []string
	Withheld bool
}

func (e *ChecksServingNothingError) Error() string {
	return fmt.Sprintf("the write leaves checks of %s that serve no requirement that is not gone: %s", e.Issue, e.Listed(e.Checks))
}

// Listed is the list of the checks by names, which has one name for each of Checks.
func (e *ChecksServingNothingError) Listed(names []string) string {
	if e.Withheld {
		names = append(slices.Clone(names), "one or more that not every reader of the issue sees")
	}
	return strings.Join(names, ", ")
}

func openInProjectSQL(node, project string) string {
	return `(` + node + `.visibility = '` + VisibilityProject + `' and coalesce(cardinality(` + node + `.parties), 0) = 0
		and ` + node + `.project_key = ` + project + `)`
}

var checksUnservedSQL = `
	select key.id, coalesce((
		select stood.id from graph_nodes stood
		where stood.kind = '` + KindRequirement + `' and stood.id = placed.to_id and ` + openInProjectSQL(`stood`, `held.project_key`) + `), '')
	from unnest($1::text[]) with ordinality as key(id, position)
	join graph_nodes held on held.kind = '` + KindCheck + `' and held.id = key.id and held.state <> '` + StateGone + `'
	cross join lateral (
		` + CurrentTupleRead(`t.to_id`, `t.to_id, t.asserted`,
	`t.from_kind = '`+KindCheck+`' and t.from_id = key.id and t.kind = '`+TuplePartOf+`' and t.to_kind = '`+KindRequirement+`'`) + `
	) placed
	where placed.asserted and not coalesce((
		select s.asserted from graph_tuples s
		where s.from_kind = '` + KindCheck + `' and s.from_id = key.id and s.kind = '` + TupleServes + `'
		  and s.to_kind = '` + KindRequirement + `' and s.to_id = placed.to_id
		order by s.seq desc
		limit 1), false)
	order by key.position
	limit 1`

var conversationStrandedSQL = `
	select issue.key, case when stranded.open then stranded.id else '' end
	from (
		select distinct named.to_id as key
		from unnest($1::text[], $2::text[]) as written(kind, id)
		cross join lateral (
			select n.to_id from graph_tuples n
			where n.from_kind = written.kind and n.from_id = written.id and n.kind = '` + TupleOfIssue + `'
			  and n.to_kind = '` + KindIssue + `' and n.asserted
			order by n.seq desc
			limit 1
		) named
	) issue
	cross join lateral (
		select o.from_id as id, ` + openInProjectSQL(`held`, `(select i.project_key from issues i where i.key = issue.key)`) + ` as open
		from graph_tuples o
		join graph_nodes held on held.kind = '` + KindCheck + `' and held.id = o.from_id and held.state <> '` + StateGone + `'
		where o.to_kind = '` + KindIssue + `' and o.to_id = issue.key and o.kind = '` + TupleOfIssue + `'
		  and o.from_kind = '` + KindCheck + `' and o.asserted
		  and not exists (
			select 1 from (
				` + CurrentTupleRead(`t.to_id`, `t.to_id, t.asserted`,
	`t.from_kind = '`+KindCheck+`' and t.from_id = o.from_id and t.kind = '`+TupleServes+`'
					and t.to_kind = '`+KindRequirement+`'`) + `
			) served
			join graph_nodes requirement on requirement.kind = '` + KindRequirement + `' and requirement.id = served.to_id
			where served.asserted and requirement.state <> '` + StateGone + `')
	) stranded
	order by issue.key, stranded.id`

func queueConversationEnd(b *store.WriteBatch, changes []conversationChange) {
	if len(changes) == 0 {
		return
	}
	var kinds, ids, checks []string
	seen := map[[2]string]bool{}
	for _, change := range changes {
		if seen[[2]string{change.kind, change.id}] {
			continue
		}
		seen[[2]string{change.kind, change.id}] = true
		kinds, ids = append(kinds, change.kind), append(ids, change.id)
		if change.kind == KindCheck {
			checks = append(checks, change.id)
		}
	}
	store.QueueAsOwner(b, store.OwnerJudgesGraphWrites, func(b *store.WriteBatch) { queueEndReads(b, kinds, ids, checks) })
}

func queueEndReads(b *store.WriteBatch, kinds, ids, checks []string) {
	if len(checks) > 0 {
		const what = "read whether each check the write changes serves the requirement it stands under"
		b.Queue(what, checksUnservedSQL, checks).QueryRow(func(row pgx.Row) error {
			var refused CheckUnservedError
			switch err := row.Scan(&refused.ID, &refused.Requirement); {
			case errors.Is(err, pgx.ErrNoRows):
				return nil
			case err != nil:
				return fmt.Errorf("%s: %w", what, err)
			}
			return &refused
		})
	}
	const what = "read the checks of each issue the write changes that serve no requirement that is not gone"
	b.Queue(what, conversationStrandedSQL, kinds, ids).Query(func(rows pgx.Rows) error {
		var refused *ChecksServingNothingError
		var issue, check string
		if _, err := pgx.ForEachRow(rows, []any{&issue, &check}, func() error {
			if refused == nil {
				refused = &ChecksServingNothingError{Issue: issue}
			}
			switch {
			case issue != refused.Issue:
			case check == "":
				refused.Withheld = true
			default:
				refused.Checks = append(refused.Checks, check)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if refused != nil {
			return refused
		}
		return nil
	})
}

func personAuthoredSQL(author string) string {
	return `(` + author + `->>'kind' = 'user' and coalesce(` + author + `->'act'->>'session', '') = ''
		and coalesce(` + author + `->'act'->>'agent', '') = '')`
}

// RequirementsOfIssues answers which of ids name a requirement that is not deleted of the
// conversation tree of one of issues: one of that issue's project, which every reader of the project
// sees, whose newest of_issue to that issue is asserted.
func RequirementsOfIssues(ctx context.Context, q store.Queryer, issues, ids []string) (map[string]bool, error) {
	rows, err := q.Query(ctx, `
		select n.id from graph_nodes n
		where n.kind = '`+KindRequirement+`' and n.id = any($1::text[]) and n.state <> '`+StateGone+`'
		  and n.visibility = '`+VisibilityProject+`' and coalesce(cardinality(n.parties), 0) = 0
		  and exists (
			select 1 from issues i
			where i.key = any($2::text[]) and i.project_key = n.project_key
			  and coalesce((
				select t.asserted from graph_tuples t
				where t.from_kind = n.kind and t.from_id = n.id and t.kind = '`+TupleOfIssue+`'
				  and t.to_kind = '`+KindIssue+`' and t.to_id = i.key
				order by t.seq desc limit 1), false))`, ids, issues)
	if err != nil {
		return nil, fmt.Errorf("read the requirements of %s: %w", strings.Join(issues, ", "), err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the requirements of %s: %w", strings.Join(issues, ", "), err)
	}
	held := make(map[string]bool, len(found))
	for _, id := range found {
		held[id] = true
	}
	return held, nil
}

var requirementOfIssueSQL = `exists (
		select 1 from graph_nodes q
		where q.kind = '` + KindRequirement + `' and q.id = linked.to_id and q.state <> '` + StateGone + `'
		  and exists (
			select 1 from graph_tuples o
			where o.from_kind = '` + KindRequirement + `' and o.from_id = q.id and o.kind = '` + TupleOfIssue + `'
			  and o.to_kind = '` + KindIssue + `' and o.to_id = issue.key and o.asserted))`

func conversationLinksFrom(linked, named string) string {
	// The offset 0 has PostgreSQL compute the key of the issue before it compares it, which store.RowByKeys needs of its values too.
	return `
	select linked.kind, linked.id, linked.link, linked.to_kind, ` + named + `
	from ` + linked + `
	cross join lateral (
		select coalesce(nullif(linked.issue, ''), (
			select o.to_id from graph_tuples o
			where o.from_kind = linked.kind and o.from_id = linked.id and o.kind = '` + TupleOfIssue + `'
			  and o.to_kind = '` + KindIssue + `' and o.asserted
			order by o.seq desc limit 1)) as key
		offset 0
	) issue
	where not coalesce(case
		when linked.kind = '` + KindSupersession + `' then case
			when linked.to_kind = '` + KindAsk + `' then exists (select 1 from ` + store.RowByKey(`asks`, `a`, `id`, `linked.to_id::uuid`) + ` where a.issue_key = issue.key)
			when linked.to_kind in ('` + KindComment + `', '` + KindMessage + `') then exists (
				select 1 from ` + store.RowByKey(`comments`, `c`, `id`, `linked.to_id::uuid`) + ` where c.issue_key = issue.key and c.deleted_at is null)
		end
		when linked.link = '` + TupleServes + `' or linked.to_kind = '` + KindRequirement + `' then ` + requirementOfIssueSQL + `
		when linked.to_kind = '` + KindAsk + `' then exists (
			select 1 from ` + store.RowByKey(`asks`, `a`, `id`, `linked.to_id::uuid`) + `
			where a.issue_key = issue.key and ` + model.AskRowNotOpenOf(`a`) + `
			  and jsonb_typeof(a.answer) = 'object'
			  and (coalesce(jsonb_typeof(a.answer->'act'), 'null') <> 'object' or a.answer->'act'->'scopes' ? '` + model.ScopeApprove + `'))
		when linked.to_kind in ('` + KindComment + `', '` + KindMessage + `') then exists (
			select 1 from ` + store.RowByKey(`comments`, `c`, `id`, `linked.to_id::uuid`) + `
			where c.issue_key = issue.key and c.deleted_at is null
			  and (` + personAuthoredSQL("c.author") + `
			       or exists (select 1 from comments r where r.reply_to = c.id and r.deleted_at is null and ` + personAuthoredSQL("r.author") + `)
			       or exists (select 1 from comments r where r.answers = c.id and r.deleted_at is null and ` + personAuthoredSQL("r.author") + `)))
		when linked.to_kind = '` + KindConstraint + `' then exists (
			select 1 from graph_nodes k
			where k.kind = '` + KindConstraint + `' and k.id = linked.to_id and k.state <> '` + StateGone + `'
			  and k.visibility = '` + VisibilityProject + `' and coalesce(cardinality(k.parties), 0) = 0
			  and k.project_key = (select i.project_key from issues i where i.key = issue.key)
			  and coalesce((
				select p.asserted from graph_tuples p
				where p.from_kind = '` + KindConstraint + `' and p.from_id = k.id and p.kind = '` + TuplePartOf + `'
				  and p.to_kind = '` + KindIssue + `' and p.to_id = issue.key
				order by p.seq desc limit 1), false))
	end, false)
	order by linked.position
	limit 1`
}

var conversationLinksSQL = conversationLinksFrom(`unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[]) with ordinality
		as linked(kind, id, link, to_kind, to_id, issue, position)`, `linked.to_id`)

var conversationRestoredSQL = conversationLinksFrom(`(
		select key.kind, key.id, '`+TuplePartOf+`' as link, placed.to_kind, placed.to_id, '' as issue, key.position
		from unnest($1::text[], $2::text[]) with ordinality as key(kind, id, position)
		cross join lateral (
			`+CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = key.kind and t.from_id = key.id and t.kind = '`+TuplePartOf+`' and t.to_kind <> '`+KindValue+`'`)+`
		) placed
		where (select held.state from graph_nodes held where held.kind = key.kind and held.id = key.id) = '`+StateGone+`'
		  and placed.asserted and placed.to_kind <> '`+KindRequirement+`'
	) linked`, `case when coalesce((
		select `+openInProjectSQL(`stood`, `(select i.project_key from issues i where i.key = issue.key)`)+` from graph_nodes stood
		where stood.kind = `+PostKindSQL(`linked.to_kind`)+` and stood.id = linked.to_id
	), `+PostKindSQL(`linked.to_kind`)+` = '`+KindComment+`') then linked.to_id else '' end`)

func conversationLinkArgs(links []conversationLink) []any {
	columns := make([][]string, 6)
	for _, link := range links {
		for index, value := range []string{link.kind, link.id, link.link, link.toKind, link.toID, link.issue} {
			columns[index] = append(columns[index], value)
		}
	}
	return []any{columns[0], columns[1], columns[2], columns[3], columns[4], columns[5]}
}

func conversationLinkRefusal(what string, row pgx.Row) error {
	var refused ConversationLinkError
	switch err := row.Scan(&refused.Kind, &refused.ID, &refused.Link, &refused.ToKind, &refused.ToID); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", what, err)
	}
	return &refused
}

func queueConversationLinks(b *store.WriteBatch, links []conversationLink) {
	const what = "read the sources and the requirements the write names"
	b.Queue(what, conversationLinksSQL, conversationLinkArgs(links)...).QueryRow(func(row pgx.Row) error {
		return conversationLinkRefusal(what, row)
	})
}

func queueConversationRestored(b *store.WriteBatch, changes []conversationChange, links []conversationLink) {
	var kinds, ids []string
	for _, change := range changes {
		if change.node == nil || change.node.State == StateGone || slices.ContainsFunc(links, func(link conversationLink) bool {
			return link.kind == change.kind && link.id == change.id && link.link == TuplePartOf
		}) {
			continue
		}
		kinds, ids = append(kinds, change.kind), append(ids, change.id)
	}
	if len(kinds) == 0 {
		return
	}
	const what = "read the source each requirement and check the write brings back stands under"
	store.QueueAsOwner(b, store.OwnerJudgesGraphWrites, func(b *store.WriteBatch) {
		b.Queue(what, conversationRestoredSQL, kinds, ids).QueryRow(func(row pgx.Row) error {
			return conversationLinkRefusal(what, row)
		})
	})
}

// CurrentValuesSQL reads the value tuples of the node $1/$2 that hold now: each one's name and
// value, through the out-direction index of the tuple log.
var CurrentValuesSQL = `
	select kind, to_id from (
		` + CurrentTupleRead(`t.kind`, `t.kind, t.to_id, t.asserted`,
	`t.from_kind = $1 and t.from_id = $2 and t.to_kind = '`+KindValue+`'`) + `
	) newest
	where asserted`

// NewestWritersSQL reads, for each tuple kind of $3, the writer of the newest tuple of that kind
// from the node $1/$2, asserted or retracted, through the out-direction index of the tuple log: who
// last wrote the text, a field or the serves of a requirement or a check.
var NewestWritersSQL = `
	select kinds.kind, newest.who
	from unnest($3::text[]) with ordinality as kinds(kind, position)
	cross join lateral (
		select ` + store.TupleWriterSQL("t") + ` as who from graph_tuples t
		where t.from_kind = $1 and t.from_id = $2 and t.kind = kinds.kind
		order by t.seq desc
		limit 1
	) newest
	order by kinds.position`
