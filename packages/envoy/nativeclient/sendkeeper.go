package nativeclient

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type sendKeeper struct {
	s       *Session
	moved   chan struct{}
	settled chan struct{}

	mu        sync.Mutex
	link      *link
	open      []*OwnSend
	bytes     int
	isClosing bool
	isOffPath bool
	left      []*OwnSend
}

func (k *sendKeeper) starts(s *Session) {
	k.s, k.moved, k.settled = s, make(chan struct{}, 1), make(chan struct{})
}

func (k *sendKeeper) wake() {
	select {
	case k.moved <- struct{}{}:
	default:
	}
}

func refusedSend(reason, why string) error {
	return fmt.Errorf("%w%s", &native.SessionSendRefused{Reason: reason}, why)
}

func (k *sendKeeper) takes(m *OwnSend) error {
	k.s.mu.Lock()
	isEnding := k.s.ending
	k.s.mu.Unlock()
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case k.isOffPath:
		return ErrNotOwnSends
	case k.isClosing, isEnding:
		return refusedSend(native.SessionSendRefusalClosing, "the session is ending or has ended")
	case !native.SessionSendFits(len(k.open), k.bytes, m.size):
		return refusedSend(native.SessionSendRefusalFull, "the session keeps as many messages as it has room for")
	}
	k.open = append(k.open, m)
	k.bytes += m.size
	if k.link == nil {
		m.outcome.Reason = native.SessionSendWaitUnavailable
		k.keep(m)
		return nil
	}
	k.wake()
	return nil
}

func (k *sendKeeper) connected(l *link) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.link = l
	for _, m := range k.open {
		m.at = m.asked
	}
}

func (k *sendKeeper) disconnected() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.link = nil
	for _, m := range k.open {
		m.leavesTry()
		m.outcome = waits(native.SessionSendWaitUnavailable)
		k.keep(m)
	}
}

func (k *sendKeeper) leavesThePath() {
	k.mu.Lock()
	k.isOffPath = true
	k.mu.Unlock()
	k.givesUp()
}

func (k *sendKeeper) closes() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.isClosing = true
	k.settles()
}

func (k *sendKeeper) settles() {
	if k.isClosing && len(k.open) == 0 {
		shut(k.settled)
	}
}

func (k *sendKeeper) givesUp() []*OwnSend {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, m := range slices.Clone(k.open) {
		k.left = append(k.left, m)
		k.end(m, m.outcome)
	}
	return slices.Clone(k.left)
}

func (k *sendKeeper) step() (wait time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.link == nil {
		return 0
	}
	now := k.s.clock.Now()
	for _, m := range slices.Clone(k.open) {
		switch {
		case now.Before(m.at):
		case m.isOut:
			k.again(m, waits(native.SessionSendWaitNoAcknowledgement), now)
		default:
			k.try(m, now)
		}
	}
	for _, m := range k.open {
		if left := m.at.Sub(now); wait == 0 || left < wait {
			wait = left
		}
	}
	return wait
}

func waits(reason string) native.SessionSendOutcome {
	return native.SessionSendOutcome{State: native.SessionSendAgain, Reason: reason}
}

func refused(reason string) native.SessionSendOutcome {
	return native.SessionSendOutcome{State: native.SessionSendRefusedForGood, Reason: reason}
}

func (k *sendKeeper) try(m *OwnSend, now time.Time) {
	m.leavesTry()
	if k.link.replaced() {
		k.again(m, waits(native.SessionSendWaitUnavailable), now)
		return
	}
	m.tries++
	err := m.suits(k.link.rights)
	if no, is := errors.AsType[*native.SessionSendRefused](err); is {
		k.end(m, refused(no.Reason))
		return
	}
	var pending Pending
	if err == nil {
		pending, err = k.link.stores(m.send)
	}
	if err != nil {
		if !errors.Is(err, errOver) {
			k.link.warnOnce("a message of the session's own cannot be sent", err)
		}
		k.again(m, waits(native.SessionSendWaitUnavailable), now)
		return
	}
	ctx, cancel := context.WithCancel(k.s.ctx)
	m.isOut, m.isPosted, m.at, m.stop = true, true, now.Add(native.SessionSendAnswerWaitMs*time.Millisecond), cancel
	number := m.number
	k.s.work.Go(func() {
		defer cancel()
		body, err := pending.Answer(ctx)
		k.answered(m, number, body, err)
	})
}

func (k *sendKeeper) answered(m *OwnSend, number uint64, body []byte, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if m.number != number {
		return
	}
	outcome := m.reads(body, err)
	if outcome.State != native.SessionSendAgain || outcome.Reason == native.SessionSendWaitStreamFull {
		m.isPosted = false
	}
	if outcome.State != native.SessionSendAgain {
		k.end(m, outcome)
		return
	}
	k.again(m, outcome, k.s.clock.Now())
	k.wake()
}

func (k *sendKeeper) refusedAt(l *link, err error) {
	if !errors.Is(err, nats.ErrPermissionViolation) {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.link != l || l.replaced() {
		return
	}
	for _, m := range slices.Clone(k.open) {
		if strings.Contains(err.Error(), "Publish to "+strconv.Quote(m.send.Subject)) {
			m.isPosted = false
			k.end(m, refused(native.SessionSendRefusalOutsideGrant))
		}
	}
}

func (k *sendKeeper) again(m *OwnSend, outcome native.SessionSendOutcome, now time.Time) {
	m.isOut, m.outcome = false, outcome
	m.at, m.asked = now.Add(native.SessionSendPause(m.tries, outcome.AfterMs)), time.Time{}
	if outcome.AfterMs > 0 {
		m.asked = now.Add(native.SessionSendPause(0, outcome.AfterMs))
	}
	k.keep(m)
}

func (k *sendKeeper) keep(m *OwnSend) {
	if m.isKept {
		return
	}
	m.isKept = true
	k.s.log.Warn(native.SessionSendKeptLine + " " + m.names.ID)
	close(m.tried)
}

func (k *sendKeeper) end(m *OwnSend, outcome native.SessionSendOutcome) {
	k.open = slices.DeleteFunc(k.open, func(other *OwnSend) bool { return other == m })
	k.bytes -= m.size
	m.leavesTry()
	m.outcome, m.isOver = outcome, true
	switch isStored := outcome.State == native.SessionSendStored; {
	case isStored && m.isKept:
		k.s.log.Info(native.SessionSendStoredLine + " " + m.names.ID)
	case !isStored && (m.isKept || outcome.State == native.SessionSendAgain):
		k.s.log.Warn("a message of the session's own is not known to be stored, and is not tried again",
			"message", m.names.ID, "reason", outcome.Reason, "may_be_stored", m.isInDoubt)
	}
	if !m.isKept {
		close(m.tried)
	}
	close(m.ended)
	k.settles()
}

func (m *OwnSend) leavesTry() {
	if m.stop != nil {
		m.stop()
		m.stop = nil
	}
	m.number++
	m.isInDoubt = m.isInDoubt || m.isPosted
	m.isOut, m.isPosted = false, false
}

func (m *OwnSend) suits(rights Rights) error {
	sender, lost := m.sender, lostOf(m.sender.Rights.Projects, rights.Projects)
	switch {
	case m.isToRole && rights.Context != m.under:
		scope, err := rights.scope()
		if err != nil {
			return err
		}
		sender.Rights = scope
	case !m.isToRole && len(lost) > 0 && !(m.isBare && m.isInDoubt):
		sender = native.SessionSender{Session: sender.Session, Subagent: sender.Subagent, Rights: sender.Rights}
		m.isBare = true
		if m.isInDoubt {
			lost = nil
		}
	default:
		return nil
	}
	send, err := m.form(sender, m.said, m.names, lost)
	if err == nil {
		m.send, m.under = send, rights.Context
	}
	return err
}

func lostOf(projects, others []string) []string {
	return slices.DeleteFunc(slices.Clone(projects), func(project string) bool { return slices.Contains(others, project) })
}

func (m *OwnSend) reads(body []byte, err error) native.SessionSendOutcome {
	reply := native.SessionSendReply{Body: body}
	fault, isFault := errors.AsType[*ServiceError](err)
	switch {
	case err == nil:
	case isFault:
		reply = native.SessionSendReply{ErrorCode: fault.Code}
	case errors.Is(err, ErrNoAnswer):
		reply = native.SessionSendReply{Status: "503"}
	case errors.Is(err, nats.ErrMaxPayload):
		return refused(native.SessionSendRefusalTooLarge)
	default:
		return waits(native.SessionSendWaitUnavailable)
	}
	if m.isToRole {
		return native.RoleSendOutcome(m.send.PublicationID, reply)
	}
	return native.AgentSendOutcome(reply)
}
