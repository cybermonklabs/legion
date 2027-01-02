package outbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// graphWriter is who the node and tuple store records as the writer of what a batch delivered.
// The event's own actor wrote the thing; that it reached a session is this process's fact and
// nobody's act, as the schema seed's writer is the seed (migration 20261109051232).
var graphWriter = model.Actor{Kind: "system", ID: "dispatch-outbox"}

// graphRows is what a record states about the store. batched are the deliveries that rest on a fast
// batch's answer, which the record states only as it takes that answer (recordBatch).
type graphRows struct {
	nodes   []graphstore.Node
	tuples  []graphstore.Tuple
	batched []graphstore.Tuple
	claims  []graphstore.Claim
}

type graphWrite struct {
	epochs []roleEpoch
	build  func(superseded map[string]struct{}) graphRows
}

type roleEpoch struct {
	role  string
	epoch uint64
}

func (w graphWrite) without(superseded map[string]struct{}) graphRows {
	if w.build == nil {
		return graphRows{}
	}
	return w.build(superseded)
}

// resolvedRole is a role of a batch as its resolution left it: the event that first routed to it
// in the order the batch reads its events, or, for a role no destination of the batch names, the
// event that first named it in its payload (addressedRoles), which is the cause the store records;
// the session holding it, empty for a role read unclaimed or whose holder is gone; whether the
// resolution reached the claim at all, which a role only a payload names never does; and when the
// publisher read that holder (roleForward.resolvedAt), which dates the claim. A claim that could
// not be read states nothing, and the role keeps the holder the store holds.
type resolvedRole struct {
	event      int64
	holder     string
	epoch      uint64
	resolved   bool
	resolvedAt time.Time
}

func (r resolvedRole) follows(known resolvedRole) bool {
	if r.epoch != 0 && known.epoch != 0 && r.epoch != known.epoch {
		return r.epoch > known.epoch
	}
	return r.resolvedAt.After(known.resolvedAt)
}

type resolvedRoles struct {
	named map[string]resolvedRole
	order []string
}

func rolesOf(events []*batchEvent) resolvedRoles {
	roles := resolvedRoles{named: map[string]resolvedRole{}}
	for _, event := range events {
		for _, dest := range event.destinationsOf {
			if dest.role == "" || dest.forward == nil {
				continue
			}
			resolution := resolvedHolder(dest.forward)
			known, held := roles.named[dest.role]
			switch {
			case !held:
				resolution.event = event.event.ID
				roles.named[dest.role] = resolution
				roles.order = append(roles.order, dest.role)
			case resolution.resolved && resolution.follows(known):
				resolution.event = known.event
				roles.named[dest.role] = resolution
			}
		}
	}
	// After every destination, so that a role a destination resolved keeps its resolution and a
	// role only an event's payload names is written unresolved.
	for _, event := range events {
		for _, role := range addressedRoles(event.event) {
			if _, held := roles.named[role]; held {
				continue
			}
			roles.named[role] = resolvedRole{event: event.event.ID}
			roles.order = append(roles.order, role)
		}
	}
	return roles
}

func (r resolvedRoles) epochs() []roleEpoch {
	var epochs []roleEpoch
	for _, role := range r.order {
		if epoch := r.named[role].epoch; epoch != 0 {
			epochs = append(epochs, roleEpoch{role: role, epoch: epoch})
		}
	}
	return epochs
}

// deliveredGraph is what the settled events of one record state about the people and agents of
// the store (graphstore): the role each event routed to with the session resolveRoleHolders
// found holding it, the session each sent mention attempt reached, and one delivered_to tuple
// per delivery of something this tree gives a node.
//
// A node and a tuple are separate facts here, and the two requirements part them.
//
// The node side is R19's: the row a store census holds a node against is "the set of distinct
// actors and sessions the tables this child projects hold", which for a session is a comment
// whose author it is and a delivery attempt the listener took against it. So a session is
// recorded here only where such a row exists - the receipt of a mention attempt the listener
// took (mentionReached) is that row's own record - and a destination this batch reached over the
// bus is not: a route delivery leaves no row in `comment_deliveries` or `message_deliveries`,
// so no table this child projects holds that session and a node for it would be a node the
// census rightly reports as projected by no row. The two writers that do see such a row record
// it there: graphstore.QueueAuthored for a comment's author, and graphstore.QueueReached where an
// attempt settles in a state the listener took it in.
//
// The tuple side is R1's: a tuple's far end is an address and never a foreign key, and a tuple
// may point at an address a later child writes. So the delivered_to tuple of a destination this
// batch reached is stated whatever node that session has yet. Only a comment's delivery is
// recorded from the near end today (deliveredItem), so an event that delivered anything else
// appends no tuple at all. An issue, a document, an ask and a message are nodes of their project
// from their own create on, but the change that records their deliveries is a later one.
//
// A delivery is a destination this batch reached, and a mention attempt the listener took. A
// mention's is recorded under the comment.delivery receipt its settle appended (mentionReached),
// by the batch that reads that receipt, however long after its comment it settled. It is one
// delivered_to tuple per mention, session and attempt, whichever of the attempt's answer and its
// receipts states it first: a session that answers its pending or failed attempt states the
// delivery under its comment.answered (api's queueAnsweredDelivery) in the transaction that
// appends the attempt's receipt, and an older build's relay can append a second receipt of an
// attempt, so a receipt whose delivery the store already states (graphReads.stated), or that an
// earlier receipt of the batch stated, states nothing again. The comment's own event
// cannot record it. Its batch reads the attempt as it stands then, and nothing holds the comment back
// for a mention of a session it sends no copy to, so that batch commonly runs before the send is
// answered and a delivery that settled after it would be recorded nowhere; and stated by both
// events, one delivery would be two rows of the log. The outbox sends a session a mention
// delivered nothing, the mention having delivered it. An attempt still pending or failed
// delivered nothing, and its receipt states nothing here. A delivery to a role ends at the role
// node: the session it was forwarded to is what the role's held_by tuple names.
//
// A session's own page, and that page's part_of the session, are written only for a session that
// claimed no role (R14): a session that claimed one is part_of that role, and the role's page is
// its page. Whether it claimed one is what this batch resolved (held, below) or, for a role an
// earlier batch resolved, what the store already holds (graphReads.inARole, which sessionsInARole
// reads before the record), since a receipt is commonly recorded in a batch that resolves no role at
// all. The session's node is written either way: the attempt's row names it.
//
// The roles and their pages are written whatever a row says of their holders, because their own
// row side is there: `comment_deliveries.target`, `messages.target` and `issues.route` each hold
// the role something was addressed to now, and the event log holds every role an event ever
// addressed (graphcensus's addressedRoles). A node is history and never goes, so each event's
// own roles are written beside the routes the batch resolved (addressedRoles): the route an
// issue event records, which an agent's write wakes nobody for and a re-route read in the same
// batch would leave unrouted, the target of a targeted message, which no route reaches, the
// role a comment's mention names on an issue routed elsewhere, and each role an answer's text
// names, which the answer's own batch routes to. Nothing read the claim of a
// role no destination names, so it is written with its page and the page's part_of and no
// held_by; a role a destination of the batch resolved keeps that resolution.
//
// at dates every row the record states but two: a role's held_by and its holder's part_of the
// role are dated by when the batch resolved the role's holder (resolvedRole.resolvedAt), because
// the store orders those claims by that time (graphstore's claimArms). A record is written once
// its owner's sends are answered, and owners publish independently, so the order records land in
// is neither the order of their events nor the order their resolutions were made in.
func deliveredGraph(events []*batchEvent, reads *graphReads, at time.Time) graphWrite {
	roles := rolesOf(events)
	return graphWrite{epochs: roles.epochs(), build: func(superseded map[string]struct{}) graphRows {
		return deliveredRows(events, roles, superseded, reads, at)
	}}
}

func deliveredRows(events []*batchEvent, roles resolvedRoles, superseded map[string]struct{}, reads *graphReads, at time.Time) graphRows {
	sessions := map[string]int64{}
	var sessionOrder []string
	var write graphRows
	stated := map[deliveredMention]struct{}{}
	recordSession := func(id string, event int64) {
		if id == "" {
			return
		}
		if _, held := sessions[id]; !held {
			sessions[id] = event
			sessionOrder = append(sessionOrder, id)
		}
	}
	for _, event := range events {
		cause := event.event.ID
		kind, id, delivers := deliveredItem(event.event)
		for _, subject := range event.outcome.reached {
			toKind, toID, ok := nodeOfSubject(subject)
			if !ok {
				continue
			}
			// The tuple alone: this destination was reached over the bus, so no projected table
			// holds it and the node is not this writer's to make (R19). The far end is an
			// address, which R1 lets a tuple point at whether a node stands there yet or not.
			if !delivers {
				continue
			}
			if tuple := deliveredTo(kind, id, toKind, toID, at, cause); slices.Contains(event.outcome.whileHeld, subject) {
				write.batched = append(write.batched, tuple)
			} else {
				write.tuples = append(write.tuples, tuple)
			}
		}
		if reached, sent := mentionReached(event.event); sent {
			recordSession(reached.session, cause)
			if _, again := stated[reached]; !again && !reads.statesDeliveryOf(cause) {
				stated[reached] = struct{}{}
				write.tuples = append(write.tuples,
					deliveredTo(graphstore.KindComment, reached.comment, graphstore.KindSession, reached.session, at, cause))
			}
		}
	}
	held := map[string]struct{}{}
	for _, role := range roles.order {
		claim := roles.named[role]
		write.nodes, write.claims = graphstore.RoleFacts(write.nodes, write.claims, role, graphWriter, at, claim.event)
		if _, former := superseded[role]; former || !claim.resolved {
			continue
		}
		toKind := ""
		if claim.holder != "" {
			toKind = graphstore.KindSession
		}
		write.claims = append(write.claims, graphstore.Claim{
			FromKind: graphstore.KindRole, FromID: role, Kind: graphstore.LinkHeldBy,
			ToKind: toKind, ToID: claim.holder,
			At: claim.resolvedAt, Who: graphWriter, SourceEvent: claim.event,
		})
		// A session holds one role at a time, so the first role of this batch that resolved to
		// it is the one it is part of; a second would state two parents from one read. The
		// tuple alone, for the reason the node side states above: a holder this batch resolved
		// over the bus is in no table this child projects, so its node is not this writer's to
		// make and one written here would be a node the census rightly reports as projected by
		// no row. A holder a comment or a settled attempt does name takes its node from the
		// writer that saw that row (graphstore.QueueAuthored, graphstore.QueueReached).
		if _, holds := held[claim.holder]; claim.holder == "" || holds {
			continue
		}
		held[claim.holder] = struct{}{}
		write.claims = append(write.claims,
			partOf(graphstore.KindSession, claim.holder, graphstore.KindRole, role, claim.resolvedAt, claim.event))
	}
	for _, session := range sessionOrder {
		cause := sessions[session]
		write.nodes = append(write.nodes, graphstore.SessionNode(session, graphWriter, at, cause))
		_, holds := held[session]
		if holds || reads.inRole(session) {
			continue
		}
		page := graphstore.SessionPageID(session)
		write.nodes = append(write.nodes, graphstore.PageNode(page, graphWriter, at, cause))
		write.claims = append(write.claims,
			partOf(graphstore.KindPage, page, graphstore.KindSession, session, at, cause))
	}
	// A role name carries no length bound (model's roleRoutePattern), and the shared agent bearer
	// can route an issue to one: a name past what an index row of graph_tuples holds fails the write
	// with "index row size ... exceeds ... 2704", and the issue's outbox never drains. The record
	// goes on without it. Every node, page and tuple whose address is past the store's bound is
	// left out, so the record still commits and the stream drains; the role's row keeps answering
	// from the old arm, and the census counts the address as a class of its own rather than a
	// difference (graphcensus). A role's own node, page and part_of are held to the bound where
	// they are stated (graphstore.RoleFacts): a role whose name fits but whose page (role/<name>)
	// does not keeps its node and loses its page, each address held to the bound on its own. The
	// rest - a role's held_by, a session and its page, a delivered_to - are left out here.
	write.nodes = slices.DeleteFunc(write.nodes, func(n graphstore.Node) bool {
		return !graphstore.AddressFits(n.ID)
	})
	unfit := func(t graphstore.Tuple) bool {
		return !graphstore.AddressFits(t.FromID) ||
			(t.ToKind != graphstore.KindValue && !graphstore.AddressFits(t.ToID))
	}
	write.tuples, write.batched = slices.DeleteFunc(write.tuples, unfit), slices.DeleteFunc(write.batched, unfit)
	write.claims = slices.DeleteFunc(write.claims, func(c graphstore.Claim) bool {
		return !graphstore.AddressFits(c.FromID) || (c.ToID != "" && !graphstore.AddressFits(c.ToID))
	})
	return write
}

// resolvedHolder is the session a role's forward says holds it now, when that was read, and whether
// the resolution reached the claim at all. The role service's answer names the session that has the
// copy, which outranks the earlier read; an answer that names none says nothing about the holder. A
// read that failed (heldStateUnresolved) reached none, and the store is told nothing rather than that
// the role is unclaimed; a holder that is not answering holds its claim still, which is the holder the
// forward carries.
func resolvedHolder(forward *roleForward) resolvedRole {
	if forward.heldState == heldStateUnresolved {
		return resolvedRole{resolvedAt: forward.resolvedAt}
	}
	if forward.service != nil {
		if answered := forward.service.answered.Load(); answered != nil && answered.Holder != "" {
			return resolvedRole{holder: answered.Holder, epoch: answered.HolderEpoch, resolved: true, resolvedAt: answered.at}
		}
	}
	return resolvedRole{holder: forward.holder, epoch: forward.holderEpoch, resolved: true, resolvedAt: forward.resolvedAt}
}

// addressedRoles are the roles an event addresses by its payload, whether or not the batch routes
// it to them: the route an issue event records the issue under (model.IssueEventPayload), the
// target of a message event (model.MessageEventPayload), the target of each mention a comment's
// create or edit names (model.CommentEventPayload), and each role an answer's text names
// (model.AskAnsweredEventPayload.NamedTargets). graphcensus's addressedRoles reads the same fields
// of the same events as a role's row side, so the census holds a role to a node exactly where
// this writes one.
func addressedRoles(event model.Event) []string {
	var roles []string
	add := func(target string) {
		if role, found := strings.CutPrefix(target, "role:"); found && role != "" {
			roles = append(roles, role)
		}
	}
	switch event.Type {
	case "issue.created", "issue.updated", "issue.closed":
		issue, _ := issueOf(event)
		add(textOf(issue.Route))
	case "message.created", "message.answered":
		message, _ := messageOf(event)
		add(textOf(message.Target))
	case "comment.created", "comment.edited":
		comment, _ := commentOf(event)
		for _, mention := range comment.Mentions {
			add(mention.Target)
		}
	case "ask.answered":
		for _, target := range namedTargets(event) {
			add(target)
		}
	}
	return roles
}

// deliveredTo is one delivery: the thing delivered, pointing at the session or the role it
// reached, caused by the event that carried it.
func deliveredTo(fromKind, fromID, toKind, toID string, at time.Time, event int64) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: fromKind, FromID: fromID, Kind: graphstore.LinkDeliveredTo,
		ToKind: toKind, ToID: toID,
		At: at, Who: graphWriter, SourceEvent: event, Asserted: true,
	}
}

// partOf hangs one node under another, as the claim it is: a page under whose page it is, and a
// session under the role it claimed, each ending when the store is told a different one.
func partOf(fromKind, fromID, toKind, toID string, at time.Time, event int64) graphstore.Claim {
	return graphstore.Claim{
		FromKind: fromKind, FromID: fromID, Kind: graphstore.LinkPartOf,
		ToKind: toKind, ToID: toID,
		At: at, Who: graphWriter, SourceEvent: event,
	}
}

func nodeOfSubject(subject string) (kind, id string, ok bool) {
	if session, found := subjectnames.AgentSession(subject); found {
		return graphstore.KindSession, session, true
	}
	if role, found := subjectnames.RoleClaim(subject); found {
		return graphstore.KindRole, role, true
	}
	return "", "", false
}

// deliveredItem is the node an event delivered, as the store records a delivery today: a
// comment, the one thing a delivery is recorded from (mentionReached is the other reading of it),
// whose id its payload carries. An event about anything else reaches its destinations all the
// same: an issue, an ask and a message are nodes of their project, and the tuple that records
// their delivery waits for the later change that records it.
func deliveredItem(event model.Event) (kind, id string, ok bool) {
	if !strings.HasPrefix(event.Type, "comment.") {
		return "", "", false
	}
	about, _ := commentOf(event)
	return graphstore.KindComment, about.ID, about.ID != ""
}

// mentionReached is the delivery a comment.delivery receipt states: the attempt it settled - the
// comment the attempt carried, its target and number - and the session that attempt reached. Only
// the receipt of an attempt the listener
// took against a session states one, R14's "an attempt the listener took is a delivery; a
// pending or failed one is not" (model.DeliveryTaken, which answers `sent` and `queued`): a
// failed attempt reached nobody, and a taken one whose resolution named no session reached
// nobody the store can name. A queued attempt is one the listener stored for a session that is
// not running, and it reaches that session when it runs again, so the later move of such an
// attempt to answered states nothing new. The session is trimmed as graphstore.QueueReached
// trims it, so the tuple points at the node that settle made.
func mentionReached(event model.Event) (deliveredMention, bool) {
	receipt, err := model.CommentDeliveryEvent.Payload(event)
	if err != nil || !model.DeliveryTaken(receipt.State) {
		return deliveredMention{}, false
	}
	reached := deliveredMention{
		comment: receipt.CommentID, target: receipt.Target,
		attempt: receipt.Attempt, session: strings.TrimSpace(textOf(receipt.SessionID)),
	}
	return reached, reached.comment != "" && reached.session != ""
}

type deliveredMention struct {
	comment, target, session string
	attempt                  int
}

type graphReads struct {
	inARole map[string]struct{}
	stated  map[int64]struct{}
}

func (r *graphReads) inRole(session string) bool {
	_, held := r.inARole[session]
	return held
}

func (r *graphReads) statesDeliveryOf(receipt int64) bool {
	_, held := r.stated[receipt]
	return held
}

func readGraphFacts(ctx context.Context, deps Deps, events []*batchEvent) (*graphReads, error) {
	inARole, err := sessionsInARole(ctx, deps, events)
	if err != nil {
		return nil, err
	}
	stated, err := statedMentionDeliveries(ctx, deps, events)
	if err != nil {
		return nil, err
	}
	return &graphReads{inARole: inARole, stated: stated}, nil
}

const statedMentionDeliverySQL = `
	select exists (
		select 1 from events e
		where e.id = any($1::bigint[])
		  and ((e.type = 'comment.delivery' and e.payload->>'comment_id' = $2::text
		        and e.payload->>'target' = $3::text and e.payload->>'attempt' = $4::int::text)
		    or (e.type = 'comment.answered' and e.payload->>'id' = (
		        select d.reply_id::text from comment_deliveries d
		        where d.comment_id = $2::text::uuid and d.target = $3::text and d.attempt = $4::int)))
	)`

func statedMentionDeliveries(ctx context.Context, deps Deps, events []*batchEvent) (map[int64]struct{}, error) {
	stated := map[int64]struct{}{}
	if err := deps.lanes.statement(func() error {
		for _, event := range events {
			reached, sent := mentionReached(event.event)
			if !sent {
				continue
			}
			delivered, err := graphstore.History(ctx, deps.Store.Pool, graphstore.KindComment, reached.comment, graphstore.TupleDeliveredTo)
			if err != nil {
				return err
			}
			var causes []int64
			for _, tuple := range delivered {
				if tuple.Asserted && tuple.ToKind == graphstore.KindSession && tuple.ToID == reached.session &&
					tuple.SourceEvent != event.event.ID {
					causes = append(causes, tuple.SourceEvent)
				}
			}
			if len(causes) == 0 {
				continue
			}
			var held bool
			if err := deps.Store.Pool.QueryRow(ctx, statedMentionDeliverySQL,
				causes, reached.comment, reached.target, reached.attempt).Scan(&held); err != nil {
				return err
			}
			if held {
				stated[event.event.ID] = struct{}{}
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which mention deliveries the store already states: %w", err)
	}
	return stated, nil
}

// sessionsInARole are the sessions the mention receipts among events reached, the attempts the
// listener took (mentionReached), that the store
// already holds in a role: a role's current held_by into the session, or the session's current
// part_of a role, each read as every current read reads a relation (graphstore.CurrentIn,
// graphstore.CurrentOut). A session that claimed a role carries no page of its own
// (deliveredGraph), and the batch that records a receipt commonly resolves no role, so its own
// resolution cannot say. The part_of outlives the claim - a session is part_of the role it
// claimed while it ran - so a session whose claim has since ended still reads as one that
// claimed a role. The reads run under the statement gate the batch's other statements take
// (lanes.statement), and a read that fails fails the record: a page written or left out on a
// guess would stand for good, while a record that fails leaves its events to be read and
// recorded again.
func sessionsInARole(ctx context.Context, deps Deps, events []*batchEvent) (map[string]struct{}, error) {
	var sessions []string
	for _, event := range events {
		if reached, sent := mentionReached(event.event); sent && !slices.Contains(sessions, reached.session) {
			sessions = append(sessions, reached.session)
		}
	}
	if len(sessions) == 0 {
		return nil, nil
	}
	inARole := map[string]struct{}{}
	if err := deps.lanes.statement(func() error {
		for _, session := range sessions {
			claimed, err := claimedARole(ctx, deps.Store.Pool, session)
			if err != nil {
				return err
			}
			if claimed {
				inARole[session] = struct{}{}
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read whether the sessions a mention reached claimed a role: %w", err)
	}
	return inARole, nil
}

// claimedARole reports whether the store holds session in a role now: a role's held_by into it,
// or its part_of a role.
func claimedARole(ctx context.Context, q store.Queryer, session string) (bool, error) {
	held, err := graphstore.CurrentIn(ctx, q, graphstore.KindSession, session, []string{graphstore.TupleHeldBy})
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(held, func(claim graphstore.Tuple) bool { return claim.FromKind == graphstore.KindRole }) {
		return true, nil
	}
	parts, err := graphstore.CurrentOut(ctx, q, graphstore.KindSession, session, []string{graphstore.TuplePartOf})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(parts, func(part graphstore.Tuple) bool { return part.ToKind == graphstore.KindRole }), nil
}
