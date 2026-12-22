package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
)

type controllerHolders struct {
	sessions map[string]struct{}
	unread   error
}

func controllerRole(role string) bool {
	claim, err := contracts.RoleClaimOf(role)
	return err == nil && claim.Project != contracts.NoProject &&
		claim.Role == contracts.ControllerRoleToken(strings.ToLower(claim.Project))
}

func personWrote(event model.Event) bool {
	return event.Actor.Kind == "user" && (event.Actor.Act == nil || event.Actor.Act.Session == "")
}

const controllerProjectsQuery = `select key from projects`

func (l *lookups) loadControllerProjects(ctx context.Context, db store.Queryer, want *wanted, deps Deps) {
	if !want.controllerCopies || deps.RoleClaims == nil || deps.Sessions == nil {
		return
	}
	// A concrete session target carries no project, and a live claim can precede its Dispatch binding.
	rows, err := db.Query(ctx, controllerProjectsQuery)
	if err == nil {
		l.controllerRoleNames, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var project string
			err := row.Scan(&project)
			return contracts.ControllerRoleToken(strings.ToLower(project)), err
		})
	}
	if err != nil {
		l.currentControllers.unread = &unansweredRecipients{err: fmt.Errorf("read controller projects: %w", err)}
	}
}

func (l *lookups) resolveCopyRoles(ctx context.Context, deps Deps, want *wanted) map[string]roleResolution {
	var resolved map[string]roleResolution
	if deps.RoleClaims != nil && deps.Sessions != nil {
		for role := range want.routedRoles {
			if controllerRole(role) && !slices.Contains(l.controllerRoleNames, role) {
				l.controllerRoleNames = append(l.controllerRoleNames, role)
			}
		}
		resolved = l.resolveControllerClaims(ctx, deps)
	}
	l.mergeControllerClaimsIntoFallback(ctx, deps, resolved)
	readings := l.readings()
	resolved = resolveUnpinnedRoleMentions(ctx, deps, resolved, readings...)
	resolved = l.resolveAdditionalCopyRoles(ctx, deps, resolved, want.routedRoles, readings)
	l.copyRoles = resolved
	return resolved
}

func (l *lookups) resolveControllerClaims(ctx context.Context, deps Deps) map[string]roleResolution {
	if len(l.controllerRoleNames) == 0 {
		return nil
	}
	resolved := resolveRoles(ctx, deps, l.controllerRoleNames)
	for _, role := range l.controllerRoleNames {
		result := resolved[role]
		if holder := result.resolution.Holder; holder != "" {
			// A session need not be responsive to hold its claim.
			if l.currentControllers.sessions == nil {
				l.currentControllers.sessions = make(map[string]struct{})
			}
			l.currentControllers.sessions[holder] = struct{}{}
		} else if result.err != nil {
			l.currentControllers.unread = &unansweredRecipients{err: errors.Join(l.currentControllers.unread,
				fmt.Errorf("read %s: %w", role, result.err))}
		}
	}
	return resolved
}

func (l *lookups) resolveAdditionalCopyRoles(ctx context.Context, deps Deps, resolved map[string]roleResolution, routed map[string]struct{}, readings []mentionDeliveries) map[string]roleResolution {
	if deps.RoleClaims == nil || deps.Sessions == nil {
		return resolved
	}
	var names []string
	var seen map[string]struct{}
	add := func(role string) {
		if _, ok := resolved[role]; ok {
			return
		}
		if _, ok := seen[role]; ok {
			return
		}
		if seen == nil {
			seen = make(map[string]struct{})
		}
		seen[role] = struct{}{}
		names = append(names, role)
	}
	if len(l.currentControllers.sessions) > 0 || l.currentControllers.unread != nil {
		for role := range routed {
			add(role)
		}
	}
	for _, mentions := range readings {
		for target := range mentions.targets.states {
			if role, ok := strings.CutPrefix(target, "role:"); ok {
				add(role)
			}
		}
	}
	if len(names) > 0 {
		if resolved == nil {
			return resolveRoles(ctx, deps, names)
		}
		for role, result := range resolveRoles(ctx, deps, names) {
			resolved[role] = result
		}
	}
	return resolved
}

// A failed attempt still proves its address. A wait on an unnamed attempt does not.
func (m mentionDeliveries) sessionAddress(sessionID string, resolved map[string]roleResolution) (mentionOutcomes, string, bool) {
	if sessionID == "" {
		return mentionOutcomes{}, "", false
	}
	if _, named := m.sessions.states[sessionID]; named {
		return m.sessions, sessionID, true
	}
	var address string
	for target, state := range m.targets.states {
		role, ok := strings.CutPrefix(target, "role:")
		if !ok || resolved[role].resolution.Holder != sessionID {
			continue
		}
		if address == "" || state < m.targets.state(address) || state == m.targets.state(address) && target < address {
			address = target
		}
	}
	return m.targets, address, address != ""
}

func (m mentionDeliveries) addressesSession(sessionID string, resolved map[string]roleResolution) bool {
	_, _, named := m.sessionAddress(sessionID, resolved)
	return named
}

func (d *destinations) controllerSession(sessionID string) bool {
	_, ok := d.controllers.sessions[sessionID]
	return ok
}

func (d *destinations) settleAbandonedMention(outcomes mentionOutcomes, key string) bool {
	if outcomes.state(key) != mentionAbandoned {
		return false
	}
	d.planMention(mentionAction{outcomes: outcomes, key: key, state: mentionAbandoned})
	d.mentionPending = true
	return true
}

func (d *destinations) allowsSession(sessionID string, deliberate bool) bool {
	controller := d.controllerSession(sessionID)
	if !controller && d.controllers.unread == nil {
		return true
	}
	if outcomes, key, named := d.mentions.sessionAddress(sessionID, d.copyRoles); named {
		if d.humanMention {
			if outcomes.kind == targetMentions {
				return d.leftTo(mentionHolds{outcomes: outcomes}, key, contracts.LegacyAgentSubject(sessionID), false) == copyGoes
			}
			return true
		}
		if d.settleAbandonedMention(outcomes, key) {
			return false
		}
	}
	if deliberate {
		return true
	}
	if !controller {
		d.controllerErr = d.controllers.unread
	}
	return false
}

func (d *destinations) allowsRole(role string, deliberate bool) bool {
	if d.wanted != nil {
		if d.wanted.routedRoles == nil {
			d.wanted.routedRoles = make(map[string]struct{})
		}
		d.wanted.routedRoles[role] = struct{}{}
	}
	holder := d.copyRoles[role].resolution.Holder
	controller := controllerRole(role) || d.controllerSession(holder)
	if !controller && (holder == "" || d.controllers.unread == nil) {
		return true
	}
	target := "role:" + role
	if _, named := d.mentions.targets.states[target]; named {
		if d.humanMention {
			return d.leftTo(mentionHolds{outcomes: d.mentions.targets}, target, contracts.RoleTopicPrefix+role, false) == copyGoes
		}
		if d.settleAbandonedMention(d.mentions.targets, target) {
			return false
		}
	}
	if deliberate {
		return true
	}
	if !controller {
		d.controllerErr = d.controllers.unread
	}
	return false
}

func (d *destinations) allowsRoute(route model.Route) bool {
	if route.Kind == "role" {
		return d.allowsRole(route.ID, false)
	}
	return d.allowsSession(route.ID, false)
}

func commentReplyAuthor(event model.Event, look lookup) (string, error) {
	if event.Type != "comment.created" || !personWrote(event) {
		return "", nil
	}
	if askID := payloadString(event.Payload, "ask_id"); askID != "" {
		if l, ok := look.(*lookups); ok {
			if err := l.failed["ask:"+canonicalID(askID)]; err != nil {
				return "", err
			}
		}
		return look.askAuthor(askID), nil
	}
	replyTo := payloadString(event.Payload, "reply_to")
	if _, err := uuid.Parse(replyTo); err != nil {
		return "", nil
	}
	author, found, err := look.rootCommentAuthor(replyTo)
	if err != nil || !found || author.Kind != "session" {
		return "", err
	}
	return author.ID, nil
}

func loadHeldControllerPolicy(ctx context.Context, deps Deps, copies []fallbackCopy, events map[int64]fallbackEvent) *lookups {
	l := &lookups{}
	want := &wanted{controllerCopies: true, routedRoles: make(map[string]struct{})}
	for _, copy := range copies {
		if role, ok := strings.CutPrefix(copy.destination, contracts.RoleTopicPrefix); ok {
			want.routedRoles[role] = struct{}{}
		}
	}
	db := deps.Store.Pool
	l.loadControllerProjects(ctx, db, want, deps)
	l.resolveCopyRoles(ctx, deps, want)

	var roots, asks []string
	for _, copy := range copies {
		_, direct := strings.CutPrefix(copy.destination, contracts.AgentTopicPrefix)
		event := events[copy.eventID].event
		if !direct || event.Type != "comment.created" || !personWrote(event) {
			continue
		}
		if askID, err := uuid.Parse(payloadString(event.Payload, "ask_id")); err == nil {
			asks = append(asks, askID.String())
		} else if parent, err := uuid.Parse(payloadString(event.Payload, "reply_to")); err == nil {
			roots = append(roots, parent.String())
		}
	}
	l.asks = make(map[string][]string)
	l.roots = make(map[string]json.RawMessage)
	l.failed = make(map[string]error)
	if err := loadFollowers(ctx, db, asks, l); err != nil {
		for _, id := range asks {
			l.failed["ask:"+id] = err
		}
	}
	if err := loadRootCommentAuthors(ctx, db, roots, l); err != nil {
		for _, id := range roots {
			l.failed["comment:"+id] = err
		}
	}
	return l
}

func (l *lookups) heldCopyDestination(held fallbackCopy, event model.Event, mentions mentionDeliveries, resolved map[string]roleResolution) (destination, mentionTarget string, contact bool, err error) {
	destination = held.destination
	person := personWrote(event)
	d := destinations{controllers: l.currentControllers, copyRoles: resolved}
	if role, ok := strings.CutPrefix(destination, contracts.RoleTopicPrefix); ok {
		target := "role:" + role
		_, named := mentions.targets.states[target]
		if d.allowsRole(role, false) {
			return destination, "", person && named, nil
		}
		if person {
			if named {
				return destination, target, true, nil
			}
			if held.kind == sessionMentions && resolved[role].resolution.Holder == held.key {
				if _, named := mentions.sessions.states[held.key]; named {
					return contracts.LegacyAgentSubject(held.key), "", true, nil
				}
			}
		}
		return "", "", false, d.controllerErr
	}
	sessionID, ok := strings.CutPrefix(destination, contracts.AgentTopicPrefix)
	if !ok {
		return destination, "", false, nil
	}
	allowed := d.allowsSession(sessionID, false)
	if person {
		if outcomes, key, named := mentions.sessionAddress(sessionID, resolved); named {
			if !allowed && outcomes.kind == targetMentions {
				return destination, key, true, nil
			}
			return destination, "", true, nil
		}
		author, err := commentReplyAuthor(event, l)
		if err != nil {
			return "", "", false, err
		}
		if author != "" && author == sessionID {
			return destination, "", true, nil
		}
	}
	if allowed {
		return destination, "", false, nil
	}
	return "", "", false, d.controllerErr
}

func allowsExpiredRoleCopy(ctx context.Context, deps Deps, role, holder string, forNextHolder bool, item contracts.Envelope) (bool, error) {
	addressedHolder := holder
	if forNextHolder {
		// A keep can outlive the current claim, so a session address cannot authorize it.
		addressedHolder = ""
	}
	if controllerRole(role) {
		return addressedRawRoleCopy(item, role, addressedHolder), nil
	}
	if holder == "" {
		return true, nil
	}
	var found lookups
	read, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	found.loadControllerProjects(read, deps.Store.Pool, &wanted{controllerCopies: true}, deps)
	found.resolveControllerClaims(read, deps)
	if _, controller := found.currentControllers.sessions[holder]; controller {
		return addressedRawRoleCopy(item, role, addressedHolder), nil
	}
	if unread := found.currentControllers.unread; unread != nil {
		// A failed claim read cannot turn automatic traffic into contact, or delay an explicit address.
		if !addressedRawRoleCopy(item, role, addressedHolder) {
			return false, unread
		}
	}
	return true, nil
}

// A legacy literal address proves contact only for the role or concrete holder it names.
func addressedRawRoleCopy(item contracts.Envelope, role, holder string) bool {
	if item.Source != "dispatch" {
		return false
	}
	var raw struct {
		Type    string      `json:"type"`
		Project string      `json:"project"`
		Actor   model.Actor `json:"actor"`
		Contact bool        `json:"controller_contact"`
		Payload struct {
			Target       string   `json:"target"`
			NamedTargets []string `json:"named_targets"`
			Mentions     []struct {
				Target string `json:"target"`
			} `json:"mentions"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(item.Payload), &raw) != nil {
		return false
	}
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return false
	}
	if raw.Type == model.ControllerFeedEventType {
		return raw.Project == claim.Project && role != "" &&
			claim.Role == contracts.ControllerRoleToken(strings.ToLower(raw.Project)) &&
			raw.Actor.Kind == model.ControllerFeedActor.Kind && raw.Actor.ID == model.ControllerFeedActor.ID
	}
	if !personWrote(model.Event{Actor: raw.Actor}) {
		return false
	}
	if raw.Contact {
		return true
	}
	addresses := func(target string) bool {
		if name, ok := strings.CutPrefix(target, "role:"); ok {
			named, err := contracts.RoleClaimOf(name)
			return err == nil && named.Key == claim.Key
		}
		return holder != "" && target == "session:"+holder
	}
	switch raw.Type {
	case "comment.created":
		for _, mention := range raw.Payload.Mentions {
			if addresses(mention.Target) {
				return true
			}
		}
		return false
	case "message.created", "message.answered":
		return addresses(raw.Payload.Target)
	case "ask.answered":
		return slices.ContainsFunc(raw.Payload.NamedTargets, addresses)
	default:
		return false
	}
}

// Prefer a role that can forward or keep the answer to sending a second copy to its holder.
// An unresponsive or undated holder still gets a concrete copy without waiting for the role.
func (d *destinations) dedupeControllerAnswer() {
	var sentTo map[string]string
	for _, dest := range d.list {
		if dest.role == "" {
			continue
		}
		result := d.copyRoles[dest.role]
		holder := result.resolution.Holder
		willKeep := result.resolution.HolderState == session.Gone && result.resolution.LastSeen != 0
		if result.err != nil || (result.resolution.State != roles.Live && !willKeep) {
			continue
		}
		if _, controller := d.controllers.sessions[holder]; !controller {
			continue
		}
		if sentTo == nil {
			sentTo = make(map[string]string)
		}
		subject := contracts.LegacyAgentSubject(holder)
		if _, delivered := d.delivered[subject]; delivered {
			sentTo[holder] = subject
		} else if _, already := sentTo[holder]; !already {
			sentTo[holder] = dest.subject
		}
	}
	if len(sentTo) > 0 {
		d.list = slices.DeleteFunc(d.list, func(dest destination) bool {
			holder := d.copyRoles[dest.role].resolution.Holder
			if dest.role == "" {
				holder, _ = strings.CutPrefix(dest.subject, contracts.AgentTopicPrefix)
			}
			keep := sentTo[holder]
			return keep != "" && keep != dest.subject
		})
	}
}
