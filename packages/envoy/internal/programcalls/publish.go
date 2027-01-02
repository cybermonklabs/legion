package programcalls

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	dispatchPostField = "dispatch_post"
	countedRolesWait  = 500 * time.Millisecond
)

var publisherLanes = []string{listenerLanePrefix, bus.DispatchTopicPrefix, contracts.GithubTopicPrefix, contracts.CITopicPrefix, native.ProgramTopicPrefix}

// publication has in lane the role that its topic names, and nothing there for a topic of no role.
type publication struct {
	*call
	rec     *record
	request listenerwire.PublishRequest
	arrived time.Time
	lane    string
	toRole  bool
	item    contracts.Envelope
	msgID   string

	role     string
	warnings []string
	holder   roleHolder
	attempts int
}

func (f *Front) servePublish(w http.ResponseWriter, r *http.Request) {
	c := f.newCall(r)
	p := &publication{call: c, rec: f.newRecord(w, r, c.caller, publishRoute), arrived: f.clock.Now()}
	ctx, cancel := clock.WithShownTimeout(f.clock, r.Context(), messageBudget)
	defer cancel()
	if r.Method != http.MethodPost {
		p.rec.fail(refusal(http.StatusMethodNotAllowed, outcomeInvalidRequest, "method not allowed"))
		return
	}
	if err := readBody(w, r, &p.request); err != nil {
		p.rec.fail(err)
		return
	}
	p.lane, p.toRole = strings.CutPrefix(p.request.Topic, contracts.RoleTopicPrefix)
	if p.toRole {
		p.rec.enterRoleSend(c.caller, cmp.Or(store.RoleClaimKeyOf(p.lane), p.lane), p.request.SourceSession)
	} else {
		p.lane = ""
	}
	if err := p.check(r); err != nil {
		p.rec.fail(err)
		return
	}
	if err := p.itemRefusal(ctx); err != nil {
		p.rec.fail(err)
		return
	}
	charge, err := f.senders.admit(c.caller, p.item, p.item.SourceSession)
	if err != nil {
		p.rec.fail(err)
		return
	}
	p.rec.charge = charge
	defer charge.settle()
	if p.toRole {
		p.toRoleService(ctx)
		return
	}
	answer, err := p.toTopic(ctx, c.senderOf(r, p.item))
	if err != nil {
		p.rec.fail(err)
		return
	}
	p.rec.accept(http.StatusOK, answer)
}

func (p *publication) check(r *http.Request) error {
	request := &p.request
	source := strings.TrimSpace(request.SourceSession)
	p.rec.lane, p.rec.source, p.rec.sourceSession = request.Topic, request.Source, request.SourceSession
	if err := p.boundTo(source, r.URL.Path); err != nil {
		return err
	}
	if isAlias(source) {
		return forbidden("task subagent addresses are only for plain direct agent messages", "source_session")
	}
	if err := p.keepForRefusal(request.KeepFor, p.lane); err != nil {
		return err
	}
	if request.ConnectedOnly && !p.toRole {
		return invalid("connected_only requires a role topic", "connected_only")
	}
	if err := p.dispatchPostRefusal(); err != nil {
		return err
	}
	if err := p.sourceRefusal(request.Source, request.SourceSession, request.Topic); err != nil {
		return err
	}
	fromDispatch := request.Source == "dispatch" && p.isDispatch(p.caller) && (request.DispatchPost != nil || request.KeepFor != "")
	if !fromDispatch {
		if err := publisherSourceRefusal(request.Source); err != nil {
			return err
		}
	}
	if strings.TrimSpace(request.Topic) == "" {
		return invalid("topic is required", "topic")
	}
	if strings.TrimSpace(request.Message) == "" {
		return invalid("message is required", "message")
	}
	if err := p.hold.publishRefusal(request.Topic); err != nil {
		return err
	}
	if err := laneRefusal(request.Topic); err != nil {
		return err
	}
	message, err := readMessageBody(request.MessageBody)
	if err != nil {
		return err
	}
	if err := p.keyRefusal(); err != nil {
		return err
	}
	key := cmp.Or(request.DedupeKey, bus.PublishDedupePrefix+cmp.Or(request.IdempotencyKey, id.New()))
	p.item = contracts.MessageEnvelope(message, request.Topic, key)
	if request.DispatchPost != nil {
		p.item.SourceEventID = bus.DispatchPostEventID(*request.DispatchPost)
	}
	p.msgID = bus.StoredMsgID(p.item)
	if request.IdempotencyKey != "" {
		p.msgID = bus.KeyedMsgID(p.item, p.item.Topic)
	}
	p.rec.item = &p.item
	return nil
}

func (p *publication) dispatchPostRefusal() error {
	post := p.request.DispatchPost
	if post == nil {
		return nil
	}
	if no := p.dispatchFieldRefusal(dispatchPostField); no != "" {
		return forbidden(no, dispatchPostField)
	}
	switch {
	case !p.toRole:
		return invalid(dispatchPostField+" is taken only on a publish to a role's topic ("+contracts.RoleTopicPrefix+"<role>)", dispatchPostField)
	case p.request.Source != "dispatch":
		return invalid(dispatchPostField+" is taken only on a publish whose source is dispatch", dispatchPostField)
	case p.request.SourceSession != "":
		return invalid(dispatchPostField+" is taken only on a publish that names no source_session", dispatchPostField)
	case !bus.ValidDispatchPost(*post):
		return invalid(fmt.Sprintf("%s names no Dispatch post: its kind must be %s or %s and its id a UUID in lower case, not kind %q and id %q",
			dispatchPostField, listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage, post.Kind, post.ID), dispatchPostField)
	}
	return nil
}

func laneRefusal(topic string) error {
	if !strings.HasPrefix(topic, bus.NotificationTopicPrefix) {
		return invalid("topic must begin with "+bus.NotificationTopicPrefix, "topic")
	}
	if strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
		return invalid("cannot publish to agent topics; use /v1/messages/send for direct agent messages")
	}
	for _, prefix := range publisherLanes {
		if strings.HasPrefix(topic, prefix) {
			return invalid("cannot publish to "+prefix+" topics; its publishers write that lane straight to NATS with their own users, and this route takes no caller's message for it", "topic")
		}
	}
	for _, form := range contracts.TopicForms(strings.TrimSpace(topic)) {
		switch {
		case bus.IsLegionWakeSubject(form):
			return invalid("cannot publish to "+form+"; the listener alone reports a Legion pod wake", "topic")
		case bus.IsLegionReportSubject(form):
			return invalid("cannot publish to "+form+"; the listener alone reports a Legion daemon's message", "topic")
		case native.ParseAgentInputSubject(form).Class != native.AgentInputOutside:
			return invalid("cannot publish to "+form+"; only the project's daemon writes an agent's input (notifications.legion.<project>.input.v1.), straight to NATS", "topic")
		}
	}
	return nil
}

func (p *publication) keyRefusal() error {
	key := p.request.DedupeKey
	if key == "" {
		return nil
	}
	if p.request.IdempotencyKey != "" {
		return invalid("dedupe_key and idempotency_key are mutually exclusive", "dedupe_key", "idempotency_key")
	}
	for _, reserved := range []string{contracts.RoleForwardDedupePrefix, contracts.TakeoverKeyPrefix} {
		if strings.HasPrefix(key, reserved) {
			return invalid("dedupe_key must not begin with the reserved prefix "+reserved, "dedupe_key")
		}
	}
	if contracts.IsLegionDaemonKey(key) {
		p.rec.legionKeyVerdict = "allow"
		if !p.caller.Daemon {
			p.rec.legionKeyVerdict = "refuse"
			if p.legionKeyPolicy == legionKeyEnforce {
				return forbidden("dedupe_key begins legion-, which only the Legion daemon's own broker token may publish under", "dedupe_key")
			}
		}
	}
	if p.request.Source == "dispatch" {
		return invalid("dedupe_key cannot be chosen for a dispatch envelope", "dedupe_key")
	}
	return nil
}

func (p *publication) itemRefusal(ctx context.Context) error {
	if err := p.item.ValidateSend(); err != nil {
		return invalid(err.Error())
	}
	topic := p.request.Topic
	if part, refused := native.RefusedSubjectPart(topic); refused {
		reason := "a message is stored under one topic"
		if p.toRole {
			reason = "a role topic names one role"
		}
		return invalid("cannot publish to "+topic+": "+reason+", so no part of it between two dots is empty or holds a *, a >, white space or a control character; it holds "+strconv.QuoteToASCII(part), "topic")
	}
	if p.toRole {
		if _, err := contracts.RoleClaimOf(p.lane); err != nil {
			return invalid(err.Error(), "topic")
		}
	}
	if err := p.tooLarge(p.item, p.msgID); err != nil {
		return err
	}
	if p.client.ReachesNoSession(topic) && p.client.AskDeployedSubjects().Uncaptured(ctx, topic) {
		return invalid("no stream subject captures "+topic+", so no session would receive it; publish to a notifications.team.<name> topic instead", "topic")
	}
	return nil
}

func (p *publication) toTopic(ctx context.Context, sender requestSender) (listenerwire.PublishResponse, error) {
	jetStream := p.client.PublishTakesJetStream(ctx, p.item.Topic)
	counted := make(chan recipientCounts, 1)
	go func() {
		if !jetStream || p.caller.Daemon {
			counted <- recipientCounts{}
			return
		}
		counted <- p.recipients(ctx)
	}()
	p.item.Sender = p.stamp(ctx, p.item.SourceSession, contracts.SubjectProjects(p.item.Topic))
	if err := p.finishedBodyTooLarge(p.item); err != nil {
		return listenerwire.PublishResponse{}, err
	}
	counts := <-counted
	item := p.item
	duplicate, err := p.store(ctx, p.rec, sender, &p.item, func() (bus.StoredAck, error) {
		return p.client.PublishAckOn(ctx, item, p.msgID, jetStream)
	}, func(seq uint64) (contracts.Envelope, error) { return p.copyOn(ctx, item.Topic, item.DedupeKey, seq) })
	if err != nil {
		return listenerwire.PublishResponse{}, err
	}
	return listenerwire.PublishResponse{
		Envelope: p.shownEnvelope(ctx, p.item), ExpectsReply: expectsReplyAnswer(p.request.ExpectsReply, p.item.ExpectsReply),
		Recipients: counts.all, RecipientsConnected: counts.connected, Duplicate: duplicate,
	}, nil
}

type recipientCounts struct{ all, connected *int }

// recipients counts the other sessions whose lists name the topic, and how many of them run. A count that
// cannot be made now is left out, and none waits for another, so that they all cost the publish one second at
// most. The lane of a controller's notices reaches only who holds that role.
func (p *publication) recipients(ctx context.Context) (counts recipientCounts) {
	ctx, cancel := clock.WithShownTimeout(p.clock, ctx, sessionReadTimeout)
	defer cancel()
	topic, sender := p.item.Topic, p.item.SourceSession
	role, lane := bus.ControllerNoticeRole(topic)
	var held map[string][]string
	var running runningSessions
	var heldErr, runningErr error
	var reads sync.WaitGroup
	if lane {
		reads.Go(func() {
			ctx, cancel := clock.WithShownTimeout(p.clock, ctx, countedRolesWait)
			defer cancel()
			held, heldErr = p.heldRoles(ctx)
		})
	}
	reads.Go(func() { running, runningErr = p.running.get(ctx) })
	followers, err := p.followers.Following(ctx, topic)
	reads.Wait()
	if err != nil || heldErr != nil || p.followers.AnyUndecoded() {
		return recipientCounts{}
	}
	followers = slices.DeleteFunc(slices.Clone(followers), func(row store.Interest) bool {
		return row.SessionID == sender || lane && !slices.Contains(held[row.SessionID], store.RoleClaimKeyOf(role))
	})
	all, live := len(followers), 0
	counts.all = &all
	if runningErr != nil {
		return counts
	}
	for _, row := range followers {
		if running.live[row.SessionID] {
			live++
		}
	}
	if live == all || running.absenceKnown {
		counts.connected = &live
	}
	return counts
}

func readRole(lane string) (key string, warnings []string) {
	claim, _ := contracts.RoleClaimOf(lane)
	if claim.Legacy && roles.Valid(claim.Role) {
		current := claim.Project + "." + claim.Role
		warnings = []string{lane + " is the old form of " + current + "; name " + current}
	}
	return claim.Key, warnings
}
