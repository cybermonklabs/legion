package outbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var graphWriter = model.Actor{Kind: "system", ID: "dispatch-outbox"}

type graphWrite struct {
	nodes  []graphstore.Node
	tuples []graphstore.Tuple
	claims []graphstore.Claim
}

type resolvedRole struct {
	event      int64
	holder     string
	resolved   bool
	resolvedAt time.Time
}

func deliveredGraph(events []*batchEvent, inARole map[string]struct{}, at time.Time) graphWrite {
	roles := map[string]resolvedRole{}
	var roleOrder []string
	sessions := map[string]int64{}
	var sessionOrder []string
	var write graphWrite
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
		for _, dest := range event.destinationsOf {
			if dest.role == "" || dest.forward == nil {
				continue
			}
			if _, held := roles[dest.role]; held {
				continue
			}
			holder, resolved := resolvedHolder(dest.forward)
			roles[dest.role] = resolvedRole{event: cause, holder: holder, resolved: resolved, resolvedAt: dest.forward.resolvedAt}
			roleOrder = append(roleOrder, dest.role)
		}
		kind, id, delivers := deliveredItem(event.event)
		for _, subject := range event.outcome.reached {
			toKind, toID, ok := nodeOfSubject(subject)
			if !ok {
				continue
			}
			if delivers {
				write.tuples = append(write.tuples, deliveredTo(kind, id, toKind, toID, at, cause))
			}
		}
		if comment, session, sent := mentionReached(event.event); sent {
			recordSession(session, cause)
			write.tuples = append(write.tuples,
				deliveredTo(graphstore.KindComment, comment, graphstore.KindSession, session, at, cause))
		}
	}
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
			FromKind: graphstore.KindRole, FromID: role, Kind: graphstore.TupleHeldBy,
			ToKind: toKind, ToID: claim.holder,
			At: claim.resolvedAt, Who: graphWriter, SourceEvent: claim.event,
		})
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
		_, claimed := inARole[session]
		if holds || claimed {
			continue
		}
		page := graphstore.SessionPageID(session)
		write.nodes = append(write.nodes, graphstore.PageNode(page, graphWriter, at, cause))
		write.claims = append(write.claims,
			partOf(graphstore.KindPage, page, graphstore.KindSession, session, at, cause))
	}
	write.nodes = slices.DeleteFunc(write.nodes, func(n graphstore.Node) bool {
		return !graphstore.AddressFits(n.ID)
	})
	write.tuples = slices.DeleteFunc(write.tuples, func(t graphstore.Tuple) bool {
		return !graphstore.AddressFits(t.FromID) ||
			(t.ToKind != graphstore.KindValue && !graphstore.AddressFits(t.ToID))
	})
	write.claims = slices.DeleteFunc(write.claims, func(c graphstore.Claim) bool {
		return !graphstore.AddressFits(c.FromID) || (c.ToID != "" && !graphstore.AddressFits(c.ToID))
	})
	return write
}

func resolvedHolder(forward *roleForward) (string, bool) {
	if forward.heldState == heldStateUnresolved {
		return "", false
	}
	return forward.holder, true
}

func addressedRoles(event model.Event) []string {
	var roles []string
	add := func(target string) {
		if role, found := strings.CutPrefix(target, "role:"); found && role != "" {
			roles = append(roles, role)
		}
	}
	switch event.Type {
	case "issue.created", "issue.updated", "issue.closed":
		add(payloadString(event.Payload, "route"))
	case "message.created", "message.answered":
		add(payloadString(event.Payload, "target"))
	case "comment.created", "comment.edited":
		values, _ := event.Payload.(map[string]any)
		mentions, _ := values["mentions"].([]any)
		for _, mention := range mentions {
			add(payloadString(mention, "target"))
		}
	case "ask.answered":
		for _, target := range payloadStrings(event.Payload, "named_targets") {
			add(target)
		}
	}
	return roles
}

func deliveredTo(fromKind, fromID, toKind, toID string, at time.Time, event int64) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: fromKind, FromID: fromID, Kind: graphstore.TupleDeliveredTo,
		ToKind: toKind, ToID: toID,
		At: at, Who: graphWriter, SourceEvent: event, Asserted: true,
	}
}

func partOf(fromKind, fromID, toKind, toID string, at time.Time, event int64) graphstore.Claim {
	return graphstore.Claim{
		FromKind: fromKind, FromID: fromID, Kind: graphstore.TuplePartOf,
		ToKind: toKind, ToID: toID,
		At: at, Who: graphWriter, SourceEvent: event,
	}
}

func nodeOfSubject(subject string) (kind, id string, ok bool) {
	if session, found := strings.CutPrefix(subject, contracts.AgentTopicPrefix); found {
		return graphstore.KindSession, session, session != ""
	}
	if role, found := strings.CutPrefix(subject, contracts.RoleTopicPrefix); found {
		return graphstore.KindRole, role, role != ""
	}
	return "", "", false
}

func deliveredItem(event model.Event) (kind, id string, ok bool) {
	if !strings.HasPrefix(event.Type, "comment.") {
		return "", "", false
	}
	id = payloadString(event.Payload, "id")
	return graphstore.KindComment, id, id != ""
}

func mentionReached(event model.Event) (comment, session string, ok bool) {
	if event.Type != "comment.delivery" || !model.DeliveryTaken(payloadString(event.Payload, "state")) {
		return "", "", false
	}
	comment = payloadString(event.Payload, "comment_id")
	session = strings.TrimSpace(payloadString(event.Payload, "session_id"))
	return comment, session, comment != "" && session != ""
}

func sessionsInARole(ctx context.Context, deps Deps, events []*batchEvent) (map[string]struct{}, error) {
	var sessions []string
	for _, event := range events {
		if _, session, sent := mentionReached(event.event); sent && !slices.Contains(sessions, session) {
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
