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
)

// graphWriter is who the node and tuple store records as the writer of what a batch read and sent.
// The event's own actor wrote the thing; that a session took a send or holds a role is this
// process's fact and nobody's act, as the schema seed's writer is the seed (migration 20261109051232).
var graphWriter = model.Actor{Kind: "system", ID: "dispatch-outbox"}

type graphWrite struct {
	nodes  []graphstore.Node
	claims []graphstore.Claim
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
	resolved   bool
	resolvedAt time.Time
}

// deliveredGraph is what the settled events of one record state about the people and agents of
// the store (graphstore): the role each event routed to with the session resolveRoleHolders
// found holding it, and the session each sent mention attempt reached. Whom a comment reached is
// in event_recipients and comment_deliveries, and no tuple states it.
//
// A session is a node only where a row names it, since a census holds each node to such a row
// (graphcensus). The receipt of a mention attempt the listener took (mentionReached) is that row's
// own record. A destination this batch reached over the bus leaves no row in `comment_deliveries`,
// so its session is no node here. The two writers that see such a row record it there:
// graphstore.QueueAuthored for a comment's author, and graphstore.QueueReached where an attempt
// settles in a state the listener took it in.
//
// A session's own page, and that page's part_of the session, are written only for a session that
// claimed no role: a session that claimed one is part_of that role, and the role's page is
// its page. Whether it claimed one is what this batch resolved (held, below) or, for a role an
// earlier batch resolved, what the store already holds (inARole, which sessionsInARole reads
// before the record), since a receipt is commonly recorded in a batch that resolves no role at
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
func deliveredGraph(events []*batchEvent, inARole map[string]struct{}, at time.Time) graphWrite {
	roles := map[string]resolvedRole{}
	var roleOrder []string
	sessions := map[string]int64{}
	var sessionOrder []string
	var write graphWrite
	for _, event := range events {
		cause := event.event.ID
		for _, dest := range event.destinationsOf {
			if dest.role == "" || dest.forward == nil {
				continue
			}
			holder, at, resolved := resolvedHolder(dest.forward)
			known, held := roles[dest.role]
			switch {
			case !held:
				roles[dest.role] = resolvedRole{event: cause, holder: holder, resolved: resolved, resolvedAt: at}
				roleOrder = append(roleOrder, dest.role)
			case resolved && at.After(known.resolvedAt):
				known.holder, known.resolved, known.resolvedAt = holder, true, at
				roles[dest.role] = known
			}
		}
		if session, reached := mentionReached(event.event); reached {
			if _, held := sessions[session]; !held {
				sessions[session] = cause
				sessionOrder = append(sessionOrder, session)
			}
		}
	}
	// After every destination, so that a role a destination resolved keeps its resolution and a
	// role only an event's payload names is written unresolved.
	for _, event := range events {
		for _, role := range addressedRoles(event.event) {
			if _, held := roles[role]; held {
				continue
			}
			roles[role] = resolvedRole{event: event.event.ID}
			roleOrder = append(roleOrder, role)
		}
	}
	held := map[string]struct{}{}
	for _, role := range roleOrder {
		claim := roles[role]
		write.nodes, write.claims = graphstore.RoleFacts(write.nodes, write.claims, role, graphWriter, at, claim.event)
		if !claim.resolved {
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
		// tuple alone: no row names a holder that this batch resolved over the bus, so a node
		// written here would be one the census rightly reports as projected by no row. A holder
		// a comment or a settled attempt does name takes its node from the writer that saw that
		// row (graphstore.QueueAuthored, graphstore.QueueReached).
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
		if _, claimed := inARole[session]; holds || claimed {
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
	// rest - a role's held_by, a session and its page - are left out here.
	write.nodes = slices.DeleteFunc(write.nodes, func(n graphstore.Node) bool {
		return !graphstore.AddressFits(n.ID)
	})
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
func resolvedHolder(forward *roleForward) (string, time.Time, bool) {
	if forward.heldState == heldStateUnresolved {
		return "", forward.resolvedAt, false
	}
	if forward.service != nil {
		if answered := forward.service.answered.Load(); answered != nil && answered.Holder != "" {
			return answered.Holder, answered.at, true
		}
	}
	return forward.holder, forward.resolvedAt, true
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

// partOf hangs one node under another, as the claim it is: a page under whose page it is, and a
// session under the role it claimed, each ending when the store is told a different one.
func partOf(fromKind, fromID, toKind, toID string, at time.Time, event int64) graphstore.Claim {
	return graphstore.Claim{
		FromKind: fromKind, FromID: fromID, Kind: graphstore.LinkPartOf,
		ToKind: toKind, ToID: toID,
		At: at, Who: graphWriter, SourceEvent: event,
	}
}

// mentionReached is the session that a comment.delivery receipt says its attempt reached. Only the
// receipt of an attempt the listener took against a session names one (model.DeliveryTaken, which
// answers `sent` and `queued`): a failed attempt reached nobody, and a taken one whose resolution
// named no session reached nobody the store can name. A queued attempt is one the listener stored
// for a session that is not running, and it reaches that session when it runs again. The session is
// trimmed as graphstore.QueueReached trims it, so this names the node that settle made.
func mentionReached(event model.Event) (session string, reached bool) {
	receipt, err := model.CommentDeliveryEvent.Payload(event)
	if err != nil || receipt.CommentID == "" || !model.DeliveryTaken(receipt.State) {
		return "", false
	}
	session = strings.TrimSpace(textOf(receipt.SessionID))
	return session, session != ""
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
		if session, reached := mentionReached(event.event); reached && !slices.Contains(sessions, session) {
			sessions = append(sessions, session)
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
