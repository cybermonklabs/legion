package outbox

import (
	"log/slog"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type controllerHolderReader interface {
	ReadControllerHolders(context.Context) (map[string]struct{}, error)
}

type controllerRecipients struct {
	holders     map[string]struct{}
	unread      error
	roles       map[string]roleResolution
	roleService bool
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
	if !want.copyPolicy && len(found.documents) == 0 && len(found.threads) == 0 &&
		len(found.primaries) == 0 && len(found.roots) == 0 && len(found.messages) == 0 {
		return nil
	}
	found.controllerRecipients = readControllerRecipients(ctx, deps)
	found.roleService = deps.RoleSender != nil
	var resolved map[string]roleResolution
	if len(found.holders) != 0 {
		resolved = resolveRoles(ctx, deps, slices.Collect(maps.Keys(want.copyRoles)))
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
	d.want.copyPolicy = true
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
	return !d.controllerSession(sessionID)
}

func (d *destinations) addRoutineRole(role, address string) {
	d.noteCopyRole(role)
	switch {
	case isControllerRole(role):
	case d.roleService:
		d.addRole(role, "publish route", address)
	case d.unread != nil:
		d.copyErr = d.unread
	case !d.controllerSession(holderOf(d.roles, role)):
		d.addRole(role, "publish route", address)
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

type lateControllerReply struct {
	session       string
	followsThread bool
}

func addControllerReply(event model.Event, look lookup, d *destinations) error {
	var root, addressed string
	var leave threadLeave
	switch event.Type {
	case "comment.created":
		if payloadString(event.Payload, "ask_id") != "" || payloadString(event.Payload, "reply_to") == "" {
			return nil
		}
		var err error
		leave, err = readThreadLeave(event, look, d, func() ([]string, error) {
			return failedMentionsOf(event, look)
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
		} else if addressed != "" && (target == "session:"+addressed || strings.HasPrefix(target, "role:")) {
			if id := payloadString(event.Payload, "id"); uuid.Validate(id) == nil {
				d.messageReplyRecipient = addressed
				d.messageReplyID = id
			}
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
	if d.want == nil && event.Type == "comment.created" && event.Actor.Kind == "session" &&
		(d.addressedController(root) || d.addressedController(addressed)) {
		body := payloadString(event.Payload, "body")
		if strings.HasPrefix(body, "inbound-keep-") && strings.HasSuffix(body, "-dispatch-agent-reply") {
			slog.Info("Task E restored refusal dispatch-agent-reply", "event", event.ID, "root", root, "addressed", addressed)
			return nil
		}
	}
	added := len(d.list)
	for index, recipient := range [2]string{root, addressed} {
		if recipient == "" || (recipient != addressed && !leave.keeps(recipient)) || event.Actor.SameAs(model.Actor{Kind: "session", ID: recipient}) {
			continue
		}
		d.addressedReplies[index] = recipient
		if recipient == addressed || d.addressedController(recipient) {
			d.addDirectSession(recipient, "publish addressed reply to", recipient, false)
		} else {
			d.lateControllerReplies[index] = lateControllerReply{
				session:       recipient,
				followsThread: event.Type == "comment.created" && recipient == root && !leave.left[root],
			}
		}
	}
	if event.Type == "comment.created" && root != "" && !leave.left[root] {
		for index := added; index < len(d.list); index++ {
			d.list[index].followsThread = d.list[index].id == root
		}
	}
	return nil
}

func (d *destinations) addLateControllerReplies() {
	for _, reply := range d.lateControllerReplies {
		if !native.ValidSubjectToken(reply.session) {
			continue
		}
		if _, selected := d.seen[contracts.LegacyAgentSubject(reply.session)]; selected {
			continue
		}
		dest := d.addDirectSession(reply.session, "publish addressed reply to", reply.session, false)
		dest.controllerReplySession = reply.session
		dest.followsThread = reply.followsThread
	}
}

func (d *destinations) dedupeControllerAnswer(item *batchEvent) {
	if d.roleService {
		return
	}
	var repeated map[string]struct{}
	for i := range d.list {
		dest := &d.list[i]
		if dest.role == "" {
			continue
		}
		if item.delivered.has(dest.subject) {
			continue
		}
		forward := eventRoleForward(Deps{}, item.event, dest.role, item.item, d.roles[dest.role])
		if forward.holder == "" || forward.err != nil || forward.skip != "" || !d.controllerSession(forward.holder) {
			continue
		}
		if !native.ValidSubjectToken(forward.holder) {
			continue
		}
		direct := contracts.LegacyAgentSubject(forward.holder)
		if _, refused := item.refused[direct]; refused {
			continue
		}
		drop := direct
		if item.delivered.has(direct) {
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
