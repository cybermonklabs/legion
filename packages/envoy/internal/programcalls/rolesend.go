package programcalls

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sameNameWait    = time.Second
	roleServiceSide = "service"
	holderUnsaid    = "it cannot say now who holds the role"
	nothingKept     = "; nothing was kept, because the publish names no source_session: " +
		"a kept copy that no session took would end with no notice to its sender"
)

type sendOutcome string

const (
	sendDelivered    sendOutcome = "delivered"
	sendKept         sendOutcome = "kept"
	sendUnclaimed    sendOutcome = sendOutcome(roles.Unclaimed)
	sendHolderLapsed sendOutcome = sendOutcome(roles.Lapsed)
	sendCapability   sendOutcome = "capability"
	sendFailed       sendOutcome = "failed"
)

func (o sendOutcome) deliveryStatus() string {
	switch o {
	case sendDelivered, sendKept:
		return string(o)
	case sendUnclaimed:
		return "skipped"
	}
	return string(sendFailed)
}

func (p *publication) toRoleService(ctx context.Context) {
	p.rec.writeRoleSend()
	p.role, p.warnings = readRole(p.lane)
	outcome, err := p.passToRole(ctx)
	if err != nil {
		p.rec.fail(err)
	}
	p.counters.roleSends.Inc([2]string{"delivery_status", outcome.deliveryStatus()})
	level := slog.LevelWarn
	switch outcome {
	case sendDelivered, sendKept, sendUnclaimed:
		level = slog.LevelInfo
	}
	p.logger.DeliveryLog(level, "listener publish role send", p.holder.session, p.item.Topic, p.item.EventID, outcome.deliveryStatus(),
		slog.String("reason", string(outcome)),
		slog.String("dedupe_key", p.item.DedupeKey),
		slog.Int("attempts", p.attempts),
		slog.String("elapsed", p.clock.Now().Sub(p.arrived).String()))
}

func (p *publication) passToRole(ctx context.Context) (sendOutcome, error) {
	if p.item.Source == "dispatch" || p.isDispatch(p.caller) {
		p.logger.Error("listener got a message of Dispatch for a role that the listener does not serve; Dispatch must send to the role service itself, and tries this message again until it does",
			slog.String("role", p.role), slog.String("event_id", p.item.EventID))
		return sendFailed, p.roles.throughListener(p.role)
	}
	caller, err := p.roleCaller(cmp.Or(p.caller.Token.Session, p.item.SourceSession))
	if err != nil {
		return sendFailed, err
	}
	unknown := ""
	switch {
	case p.request.KeepFor != "":
		unknown = "keep_for"
	case !p.keeps() && caller.Kind != native.RoleCallerDaemon && caller.Kind != native.RoleCallerUnnamed:
		unknown = "keep"
	}
	if unknown != "" {
		return sendFailed, invalid(fmt.Sprintf("%s is not taken for role %s: the role service serves it, and keeps each message by its own rule", unknown, p.role), unknown)
	}
	p.item.Sender = p.stamp(ctx, p.item.SourceSession, contracts.SubjectProjects(p.item.Topic))
	if err := p.finishedBodyTooLarge(p.item); err != nil {
		return sendFailed, err
	}
	send, err := p.roleRequest(caller)
	if err != nil {
		return sendFailed, err
	}
	p.attempts++
	answer, err := p.roles.send(ctx, caller, send)
	if errors.Is(err, errRoleCallTooLarge) || answer.Reason == native.RoleSendRefusalTooLarge {
		p.counters.roleSendsTooLarge.Inc([2]string{"caller_kind", caller.Kind}, [2]string{"side", roleServiceSide})
	}
	if err != nil {
		failed := p.roles.silent(p.role, err)
		if away, ok := errors.AsType[*roleAway](failed); ok && errors.Is(err, errRoleServiceSilent) {
			p.rec.charge.stored()
			away.maybeDone = true
		}
		return sendFailed, failed
	}
	if answer.Outcome == native.RoleSendOutcomeRefused && answer.Reason == native.RoleSendRefusalNoSourceSession {
		return p.forNobody(ctx)
	}
	return p.answered(ctx, answer)
}

func (p *publication) keeps() bool { return p.request.Keep == nil || *p.request.Keep }

func (p *publication) roleRequest(caller roleCaller) (native.RoleSendRequest, error) {
	name, err := contracts.RoleClaimOf(p.role)
	if err != nil {
		return native.RoleSendRequest{}, invalid(err.Error(), "topic")
	}
	item := p.item
	if caller.Kind == native.RoleCallerUnnamed {
		item.DedupeKey += "." + textDigest(item)
	}
	envelope, err := json.Marshal(item)
	if err != nil {
		return native.RoleSendRequest{}, err
	}
	projects := contracts.SubjectProjects(item.Topic)
	slices.Sort(projects)
	mode := native.RoleDeliveryOrdinary
	if p.request.ConnectedOnly {
		mode = native.RoleDeliveryConnectedOnly
	}
	return native.RoleSendRequest{
		PublicationID: item.DedupeKey, Role: name.Role, Project: name.Project, Projects: projects, Envelope: envelope, DeliveryMode: mode,
	}, nil
}

// textDigest tells apart two messages that callers with no name send under one key.
func textDigest(item contracts.Envelope) string {
	text := sha256.New()
	for _, part := range []string{item.Topic, item.PayloadSummary, item.Payload} {
		_, _ = fmt.Fprintf(text, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(text.Sum(nil))
}

// forNobody answers a publish that names no sender to a role that no live session holds. The service kept
// nothing, and says nothing of the holder.
func (p *publication) forNobody(ctx context.Context) (sendOutcome, error) {
	held, err := p.resolve(ctx, nil, p.role)
	if err != nil {
		return sendFailed, err
	}
	if held.state == roles.Live {
		held.state, held.sessionState = roles.Lapsed, listenerwire.SessionUnresponsive
	}
	outcome, refused := sendHolderLapsed, outcomeRoleNoSourceSession
	var sameName []string
	switch {
	case held.state == roles.Unclaimed:
		outcome, sameName = sendUnclaimed, p.heldUnderProjects(ctx)
	case !p.sees(ctx, held.session):
		return sendFailed, p.roles.later(p.role, 0, holderUnsaid)
	}
	why := nothingKept
	if !p.keeps() {
		why, refused = "", holderOutcome(held)
	}
	return outcome, p.noHolder(held, sameName, why, refused)
}

func holderOutcome(held roleHolder) requestOutcome {
	if held.state == roles.Lapsed {
		return outcomeRoleLapsed
	}
	return outcomeRoleUnclaimed
}

func (p *publication) noHolder(held roleHolder, sameName []string, why string, outcome requestOutcome) error {
	p.holder, p.rec.holder = held, held.session
	answer := holderRefusal(p.role, held, sameName)
	answer.Error += why
	return &refused{status: http.StatusNotFound, outcome: outcome, text: answer.Error, body: answer}
}

// heldUnderProjects are the topics of the roles of this bare name that sessions hold for a project, without
// those that the caller may not know of.
func (p *publication) heldUnderProjects(ctx context.Context) []string {
	asked, _ := contracts.RoleClaimOf(p.role)
	if asked.Project != contracts.NoProject {
		return nil
	}
	ctx, cancel := clock.WithShownTimeout(p.clock, ctx, sameNameWait)
	defer cancel()
	claims, err := p.heldRoles(ctx)
	if err != nil {
		return nil
	}
	var held []string
	for holder, keys := range claims {
		for _, key := range keys {
			project, name := contracts.ParseRoleClaimKey(key)
			if project == contracts.NoProject || name != asked.Role {
				continue
			}
			if no, err := p.hold.refuses(project); err == nil && !no && p.sees(ctx, holder) {
				held = append(held, contracts.RoleTopicPrefix+key)
			}
		}
	}
	slices.Sort(held)
	return held
}

func (p *publication) answered(ctx context.Context, answer native.RoleSendAnswer) (sendOutcome, error) {
	p.item.EventID = answer.EventID
	p.holder = roleHolder{state: roles.Unclaimed}
	if h := answer.Holder; h != nil && p.sees(ctx, h.Session) {
		p.holder = roleHolder{
			state: roles.Lapsed, session: h.Session, sessionState: listenerwire.SessionState(h.HolderState), process: h.Process, epoch: h.HolderEpoch,
		}
		if p.holder.sessionState == listenerwire.SessionLive {
			p.holder.state = roles.Live
		}
	}
	switch answer.Outcome {
	case native.RoleSendOutcomeDelivered:
		p.rec.charge.stored()
		p.rec.holder = p.holder.session
		p.item.HolderEpoch = envelopeEpoch(p.holder.epoch)
		p.rec.accept(http.StatusOK, listenerwire.PublishResponse{
			Envelope: p.shownEnvelope(ctx, p.item), ExpectsReply: expectsReplyAnswer(p.request.ExpectsReply, p.item.ExpectsReply),
			Holder: p.holder.session, HolderState: p.holder.sessionState, Warnings: p.warnings,
		})
		return sendDelivered, nil
	case native.RoleSendOutcomeStored:
		p.rec.charge.stored()
		outcome, status := sendKept, http.StatusAccepted
		if !p.keeps() {
			outcome, status = sendDelivered, http.StatusOK
		}
		p.rec.accept(status, listenerwire.PublishResponse{
			Envelope: p.shownEnvelope(ctx, p.item), ExpectsReply: expectsReplyAnswer(p.request.ExpectsReply, p.item.ExpectsReply),
			Kept: p.keeps(), Warnings: p.warnings,
		})
		return outcome, nil
	case native.RoleSendOutcomeEnded:
		return sendFailed, refusal(http.StatusGone, outcomeRoleMessageEnded, fmt.Sprintf(
			"envoy: the message to role %s under this key has ended unread (%s); a repeat stores nothing, so send it under a new key if it still matters", p.role, answer.Reason))
	case native.RoleSendOutcomeRefused:
		return p.refusedByRole(ctx, answer.Reason)
	}
	return sendFailed, p.unavailable(answer)
}

func envelopeEpoch(epoch uint64) *int64 {
	if epoch == 0 || epoch > math.MaxInt64 {
		return nil
	}
	return new(int64(epoch))
}

func (p *publication) unavailable(answer native.RoleSendAnswer) error {
	retry := time.Duration(answer.RetryAfterMS) * time.Millisecond
	if answer.Reason == native.RoleUnavailableSenderRateLimited {
		seconds := max(1, int((retry+time.Second-1)/time.Second))
		return rateLimited(listenerwire.SenderRateLimited{
			Error:             fmt.Sprintf("Your sending is rate limited. This message was not sent. You can send it again after %s.", quantity(seconds, "second", "seconds")),
			RetryAfterSeconds: seconds,
		})
	}
	away := p.roles.later(p.role, retry, "it took no message now")
	if answer.Reason == native.RoleUnavailableMaybeStored {
		p.rec.charge.stored()
		away.cause, away.maybeDone = errors.New("it does not know whether the message is stored"), true
	}
	return away
}

func (p *publication) refusedByRole(ctx context.Context, reason string) (sendOutcome, error) {
	switch reason {
	case native.RoleSendRefusalUnclaimed:
		return sendUnclaimed, p.noHolder(roleHolder{state: roles.Unclaimed}, p.heldUnderProjects(ctx), "", outcomeRoleUnclaimed)
	case native.RoleSendRefusalHolderLapsed:
		return sendHolderLapsed, p.noHolder(p.holder, nil, "", holderOutcome(p.holder))
	case native.RoleSendRefusalSessionStopped:
		return sendFailed, refusal(http.StatusConflict, outcomeSessionStopped,
			fmt.Sprintf("role %s has no live holder, and a publish that asks for a running session keeps nothing", p.role))
	case native.RoleSendRefusalForbiddenMode:
		text := fmt.Sprintf("the holder of role %s cannot take this message's delivery mode", p.role)
		return sendCapability, &refused{status: http.StatusForbidden, outcome: outcomeCapabilityRefused, text: text,
			body: listenerwire.CapabilityRefusal{Error: text, Reason: string(sendCapability), Holder: p.holder.session}}
	case native.RoleSendRefusalKeyTaken:
		return sendFailed, refusal(http.StatusConflict, outcomeForwardKeyConflict,
			fmt.Sprintf("envoy: this key already names another message to role %s, so nothing was stored; send this one under a key of its own", p.role))
	case native.RoleSendRefusalTooLarge:
		return sendFailed, refusal(http.StatusRequestEntityTooLarge, outcomeTooLarge, fmt.Sprintf("the message is larger than the role service keeps for role %s", p.role))
	case native.RoleSendRefusalTopicNotInProject:
		return sendFailed, refusal(http.StatusForbidden, outcomeNotInProject,
			fmt.Sprintf("role %s works for a project that this request's credential does not name", p.role), "topic")
	}
	return sendFailed, forbidden(fmt.Sprintf("the role service refuses this sender for role %s: %s", p.role, reason))
}

// holderRefusal gets in sameName the topics of the roles of the same name that sessions hold for projects.
func holderRefusal(role string, held roleHolder, sameName []string) listenerwire.RoleRefusal {
	answer := listenerwire.RoleRefusal{Reason: held.state}
	if held.state != roles.Lapsed {
		answer.Error = "no holder for role " + role
		if len(sameName) > 0 {
			answer.Error += "; a role of this name is held as " + strings.Join(sameName, " and as ")
		}
		return answer
	}
	answer.Holder, answer.HolderEpoch, answer.HolderState = held.session, held.epoch, held.sessionState
	answer.ClientInstanceID, answer.HandedBack, answer.ClaimReleased = held.process, held.handedBack, new(false)
	lastSeen := " (last seen unavailable)"
	if held.lastSeen != 0 {
		answer.LastSeen = new(held.lastSeen)
		lastSeen = fmt.Sprintf(" (last seen %d)", held.lastSeen)
	}
	answer.Error = fmt.Sprintf("role %s holder %s lapsed; claim retained%s", role, held.session, lastSeen)
	return answer
}
