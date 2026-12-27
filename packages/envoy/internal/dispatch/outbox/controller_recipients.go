package outbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type controllerHolderReader interface {
	ReadControllerHolders(context.Context) (map[string]struct{}, error)
}

type controllerRecipients struct {
	holders map[string]struct{}
	unread  error
	roles   map[string]roleResolution
}

func readControllerRecipients(ctx context.Context, deps Deps) controllerRecipients {
	reader, ok := deps.RoleClaims.(controllerHolderReader)
	if !ok {
		return controllerRecipients{}
	}
	holders, err := reader.ReadControllerHolders(ctx)
	if err != nil {
		err = &unansweredRecipients{err: fmt.Errorf("read controller claims: %w", err)}
	}
	return controllerRecipients{holders: holders, unread: err}
}

func prepareRecipientRoles(ctx context.Context, deps Deps, want *wanted, found *lookups) map[string]roleResolution {
	resolved := resolveUnpinnedRoleMentions(ctx, deps, found.readings()...)
	if !want.copyPolicy && len(found.documents) == 0 && len(found.threads) == 0 &&
		len(found.primaries) == 0 && len(found.roots) == 0 && len(found.messages) == 0 {
		return resolved
	}
	found.controllerRecipients = readControllerRecipients(ctx, deps)
	if len(found.holders) != 0 || found.unread != nil {
		var pending []string
		for role := range want.copyRoles {
			if _, ok := resolved[role]; !ok {
				pending = append(pending, role)
			}
		}
		if len(pending) > 0 {
			additional := resolveRoles(ctx, deps, pending)
			if resolved == nil {
				resolved = additional
			} else {
				maps.Copy(resolved, additional)
			}
		}
	}
	found.roles = resolved
	return resolved
}

func (d *destinations) noteCopyRole(role string) {
	if d.want == nil {
		return
	}
	if d.want.copyRoles == nil {
		d.want.copyRoles = make(map[string]struct{})
	}
	d.want.copyRoles[role] = struct{}{}
}

func (d *destinations) controllerSession(sessionID string) bool {
	_, controller := d.holders[sessionID]
	return controller
}

func (d *destinations) addressedController(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	if d.controllerSession(sessionID) {
		return true
	}
	if d.unread != nil {
		d.copyErr = d.unread
	}
	return false
}

func (d *destinations) allowsRoutineSession(sessionID string) bool {
	if d.want != nil {
		d.want.copyPolicy = true
		return true
	}
	if !d.hasIntents && d.mentions.decidesCopyFor(sessionID) {
		return true
	}
	if d.unread != nil {
		d.copyErr = d.unread
		return false
	}
	return !d.controllerSession(sessionID)
}

func (d *destinations) addRoutineRole(role, address string) {
	if d.want != nil {
		d.want.copyPolicy = true
	}
	d.noteCopyRole(role)
	holder := d.roles[role].resolution.Holder
	if !isControllerRole(role) && !d.controllerSession(holder) {
		_, named := d.mentions.unpinnedTargets[address]
		if d.unread == nil || !d.hasIntents && named {
			d.addRole(role, "publish route", address)
		} else {
			d.copyErr = d.unread
		}
		return
	}
	if !d.hasIntents {
		if _, named := d.mentions.unpinnedTargets[address]; named {
			if d.leftTo(mentionHolds{outcomes: d.mentions.targets}, address, contracts.RoleTopicPrefix+role, false) == copyGoes {
				d.addRole(role, "publish route", address)
			}
			return
		}
	}
	if !d.hasIntents && d.mentions.decidesCopyFor(holder) {
		d.addWorkingSession(holder, "publish mention fallback to", holder)
	}
}

func answeredCommentSession(event model.Event, look lookup) (string, error) {
	id := payloadString(event.Payload, "answers")
	if _, err := uuid.Parse(id); err != nil {
		return "", nil
	}
	return look.answeredCommentAuthor(id)
}

func commentReplySessions(event model.Event, look lookup) (root, answered string, err error) {
	if event.Type != "comment.created" {
		return "", "", nil
	}
	if askID := payloadString(event.Payload, "ask_id"); askID != "" {
		if _, err := look.followers(askID); err != nil {
			return "", "", err
		}
		root = look.askAuthor(askID)
	} else if replyTo := payloadString(event.Payload, "reply_to"); replyTo != "" {
		if _, parseErr := uuid.Parse(replyTo); parseErr == nil {
			comment, err := look.rootComment(replyTo)
			if err != nil {
				return "", "", err
			}
			if comment.author != nil {
				author, _, err := decodeAuthor(comment.author, "comment", replyTo)
				if err != nil {
					return "", "", err
				}
				if author.Kind == "session" {
					root = author.ID
				}
			}
		}
	}
	answered, err = answeredCommentSession(event, look)
	return root, answered, err
}

func addControllerReply(event model.Event, look lookup, d *destinations) error {
	if d.want == nil && len(d.holders) == 0 && d.unread == nil {
		return nil
	}
	var root, addressed string
	var leave threadLeave
	switch event.Type {
	case "comment.created":
		if payloadString(event.Payload, "ask_id") != "" || payloadString(event.Payload, "reply_to") == "" {
			return nil
		}
		var err error
		leave, err = readThreadLeave(event, look, d, func() (map[string]string, error) {
			return d.mentions.fallbackKeys, nil
		})
		if err != nil {
			return err
		}
		root, addressed, err = commentReplySessions(event, look)
		if err != nil {
			return err
		}
	case "comment.answered":
		var err error
		addressed, err = answeredCommentSession(event, look)
		if err != nil {
			return err
		}
	case "message.created", "message.answered":
		parent := payloadString(event.Payload, "in_reply_to")
		if parent == "" {
			return nil
		}
		target := payloadString(event.Payload, "target")
		if target != "" && !payloadBool(event.Payload, "inherited_target") &&
			target != payloadString(event.Payload, "thread_target") {
			return nil
		}
		author, found, err := look.messageAuthor(parent)
		if err != nil {
			return err
		}
		if found && author.Kind == "session" {
			addressed = author.ID
		}
		if target == "" {
			root, err = look.rootMessageAuthor(parent)
			if err != nil {
				return err
			}
		} else if d.hasIntents && addressed != "" &&
			(target == "session:"+addressed || strings.HasPrefix(target, "role:")) {
			d.messageReplyRecipient = addressed
		}
	default:
		return nil
	}
	if d.want != nil {
		d.want.copyPolicy = true
	}
	if root == "" && addressed == "" {
		return nil
	}
	added := len(d.list)
	for _, recipient := range [2]string{root, addressed} {
		if (recipient == addressed || leave.keeps(recipient)) && !event.Actor.SameAs(model.Actor{Kind: "session", ID: recipient}) && d.addressedController(recipient) {
			d.addSession(recipient, "publish addressed reply to", recipient)
		}
	}
	if event.Type == "comment.created" && root != "" && !leave.left[root] {
		for index := added; index < len(d.list); index++ {
			d.list[index].followsThread = d.list[index].id == root
		}
	}
	return nil
}

func loadHeldControllerRecipients(ctx context.Context, deps Deps, copies []fallbackCopy, events map[int64]fallbackEvent) (*lookups, error) {
	policy := readControllerRecipients(ctx, deps)
	if len(policy.holders) == 0 && policy.unread == nil {
		return &lookups{controllerRecipients: policy}, nil
	}
	want := newWanted()
	for _, copy := range copies {
		session, direct := strings.CutPrefix(copy.destination, contracts.AgentTopicPrefix)
		if _, controller := policy.holders[session]; direct && (controller || policy.unread != nil) {
			_, _, _ = commentReplySessions(events[copy.eventID].event, want)
		}
	}
	look, err := loadLookups(ctx, deps.Store.Pool, want)
	if err != nil {
		return nil, err
	}
	look.controllerRecipients = policy
	return look, nil
}

func (l *lookups) heldControllerDestination(held fallbackCopy, event model.Event, mentions mentionDeliveries, forward *roleForward) (destination string, invalid bool, err error) {
	if role, isRole := strings.CutPrefix(held.destination, contracts.RoleTopicPrefix); isRole {
		if held.kind == targetMentions && held.key == "role:"+role {
			return held.destination, false, nil
		}
		controllerRole := isControllerRole(role)
		if forward != nil {
			if _, controller := l.holders[forward.holder]; controller || controllerRole {
				if held.kind == sessionMentions && held.key == forward.holder && mentions.decidesCopyFor(held.key) {
					subject, valid := addDirectSession(held.key)
					return subject, !valid, nil
				}
				return "", false, nil
			}
		}
		if controllerRole {
			return "", false, nil
		}
		if l.unread != nil {
			return "", false, l.unread
		}
		return held.destination, false, nil
	}
	session, direct := strings.CutPrefix(held.destination, contracts.AgentTopicPrefix)
	_, controller := l.holders[session]
	if !direct || !controller && l.unread == nil || mentions.decidesCopyFor(session) {
		return held.destination, false, nil
	}
	root, answered, err := commentReplySessions(event, l)
	if err != nil {
		return "", false, err
	}
	if root == session || answered == session {
		return held.destination, false, nil
	}
	if !controller {
		return "", false, l.unread
	}
	return "", false, nil
}

func (d *destinations) dedupeControllerAnswer(item *batchEvent) {
	var repeated map[string]struct{}
	for i := range d.list {
		dest := &d.list[i]
		if dest.role == "" {
			continue
		}
		if _, settled := item.delivered[dest.subject]; settled {
			continue
		}
		forward := eventRoleForward(item.event.Type, dest.role, item.item, d.roles[dest.role])
		if forward.holder == "" || forward.err != nil || forward.skip != "" || !d.controllerSession(forward.holder) {
			continue
		}
		direct, valid := addDirectSession(forward.holder)
		if !valid {
			continue
		}
		if _, refused := item.refused[direct]; refused {
			continue
		}
		drop := direct
		if _, sent := item.delivered[direct]; sent {
			drop = dest.subject
		} else {
			if _, selected := d.seen[direct]; !selected {
				continue
			}
			if _, coalesced := repeated[direct]; coalesced {
				continue
			}
			dest.coalescedSubject = direct
		}
		if repeated == nil {
			repeated = make(map[string]struct{})
		}
		repeated[drop] = struct{}{}
	}
	if len(repeated) != 0 {
		d.list = slices.DeleteFunc(d.list, func(dest destination) bool {
			_, drop := repeated[dest.subject]
			return drop
		})
	}
}
