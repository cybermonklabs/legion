package nativeclient

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNotOwnSends is the error of a send where the session may not store its own messages (Rights.OwnSends), or is
// back on the old path. Nothing of the message went out, and its caller sends it through the listener.
var ErrNotOwnSends = errors.New("nativeclient: the session may not store its own messages, so they go through the listener")

// OwnSend is a message that the session stores itself, from the call that took it until its end. The session has
// it in memory alone.
type OwnSend struct {
	keeper   *sendKeeper
	form     sendForm
	isToRole bool
	sender   native.SessionSender
	said     native.SessionSendText
	names    native.SessionSendNames
	size     int

	tried, ended chan struct{}

	send      native.SessionSend
	under     string
	isBare    bool
	outcome   native.SessionSendOutcome
	isKept    bool
	isOver    bool
	isOut     bool
	isPosted  bool
	isInDoubt bool
	tries     int
	at, asked time.Time
	number    uint64
	stop      context.CancelFunc
}

type sendForm func(sender native.SessionSender, said native.SessionSendText, names native.SessionSendNames, lost []string) (native.SessionSend, error)

// SendResult is where an OwnSend stands. Its State is native.SessionSendStored, native.SessionSendRefusedForGood, or
// native.SessionSendAgain for a message that the session keeps and tries again. Ended says that this is the last
// word: with native.SessionSendAgain the session has then given the message up, and Reason is that of its last try.
//
// MayBeStored says of a message that is not known to be stored that a try of it had no answer, so the log can hold it.
// Where it is false, the message is not stored, and the caller can send it in another way.
type SendResult struct {
	native.SessionSendOutcome
	Ended       bool
	MayBeStored bool
}

// ID names the message, in the log and in the program's own.
func (m *OwnSend) ID() string { return m.names.ID }

// Tried is closed once the first try is over: Result then says that the message is stored, refused or kept.
func (m *OwnSend) Tried() <-chan struct{} { return m.tried }

// Ended is closed once Result is the last word on the message. Each message comes to that, at the latest as the
// session closes.
func (m *OwnSend) Ended() <-chan struct{} { return m.ended }

// Result says where the message stands now. Before Tried it is native.SessionSendAgain without a reason.
func (m *OwnSend) Result() SendResult {
	m.keeper.mu.Lock()
	defer m.keeper.mu.Unlock()
	isStored := m.outcome.State == native.SessionSendStored
	return SendResult{SessionSendOutcome: m.outcome, Ended: m.isOver, MayBeStored: !isStored && (m.isPosted || m.isInDoubt)}
}

// SendToAgent stores a message to an agent in the log. It returns at once, and the session tries until the message is
// stored or refused for good, over every new connection too.
//
// The session sets the Session and the Rights of sender, an empty ID of names to a new one and an At of 0 to the
// present. It forms the message once, under its rights at the moment of the call, and sends the same at each try.
// Only where it has lost one of its projects by a later try, the message goes on with the session's id alone as its
// sender, and under no project where its address named the lost one. Where a try before had no answer the address
// stays, since under another one the log could store the message twice. The server then refuses it ("outside_grant").
//
// A try has no limit of age. The log drops a repeat of the same ID for 72 hours after it stored the message: a try
// after that can store a second copy.
//
// The error is ErrNotOwnSends, or a *native.SessionSendRefused for a message that the form does not take, that finds
// no room ("full") or that comes while the session ends ("closing"). Another error says that the session's own rights
// cannot be read or the message cannot be written. The session keeps nothing of it in any of these cases.
func (s *Session) SendToAgent(sender native.SessionSender, to native.AgentSendTarget, said native.SessionSendText, names native.SessionSendNames) (*OwnSend, error) {
	return s.stores(sender, said, names, false, func(sender native.SessionSender, said native.SessionSendText, names native.SessionSendNames, lost []string) (native.SessionSend, error) {
		to := to
		if len(lost) > 0 && (to.Project == "" || slices.Contains(lost, to.Project)) {
			to.Project = contracts.NoProject
		}
		return native.AgentSend(sender, to, said, names)
	})
}

// SendToTeam stores a message to all who follow topic in the log. All else is as with SendToAgent, the limit of 72
// hours on dropped repeats too.
func (s *Session) SendToTeam(sender native.SessionSender, topic string, said native.SessionSendText, names native.SessionSendNames) (*OwnSend, error) {
	return s.stores(sender, said, names, false, func(sender native.SessionSender, said native.SessionSendText, names native.SessionSendNames, _ []string) (native.SessionSend, error) {
		return native.TeamSend(sender, topic, said, names)
	})
}

// SendToRole asks the role service to store a message to a role. The request states the session's rights, so under
// other rights the session forms it anew from the same text and names. The service knows a repeat by the key of names,
// or by its ID where it has no key. All else is as with SendToAgent. A host without roles (NATSConfig.NoRoles) gets
// no answer of the role service, so it never calls this.
func (s *Session) SendToRole(sender native.SessionSender, to native.RoleSendTarget, said native.SessionSendText, names native.SessionSendNames) (*OwnSend, error) {
	return s.stores(sender, said, names, true, func(sender native.SessionSender, said native.SessionSendText, names native.SessionSendNames, _ []string) (native.SessionSend, error) {
		return native.RoleSend(sender, to, said, names)
	})
}

// CloseSends takes no more messages of the session's own, and goes on with those that it keeps until each has ended,
// for 11 minutes at most, or until ctx ends. It gives up what is left then, and returns every message that the
// session has given up. Each of them is Ended too. A message that is refused for good meanwhile is not among them: only
// its own Ended and Result tell that.
//
// A host calls it before Stop, End, HandOver or Close: those give no time to a message, and Close gives up each one
// that is left. All else of the session goes on meanwhile.
func (s *Session) CloseSends(ctx context.Context) (left []*OwnSend) {
	s.sends.closes()
	timer := s.clock.NewTimer(native.SessionSendCloseWaitMs * time.Millisecond)
	defer timer.Stop()
	select {
	case <-s.sends.settled:
	case <-timer.C():
	case <-ctx.Done():
	}
	return s.sends.givesUp()
}

func (s *Session) stores(sender native.SessionSender, said native.SessionSendText, names native.SessionSendNames, isToRole bool, form sendForm) (*OwnSend, error) {
	rights, _ := s.present()
	if !rights.OwnSends {
		return nil, ErrNotOwnSends
	}
	scope, err := rights.scope()
	if err != nil {
		return nil, err
	}
	sender.Session, sender.Rights = s.cfg.Session, scope
	if names.ID == "" {
		names.ID = newRequestID()
	}
	if names.At == 0 {
		names.At = s.clock.Now().UnixMilli()
	}
	sender.Roles = slices.Clone(sender.Roles)
	names.Key, said.ExpiresAt = ownCopy(names.Key), ownCopy(said.ExpiresAt)
	send, err := form(sender, said, names, nil)
	if err != nil {
		return nil, err
	}
	m := &OwnSend{
		keeper: &s.sends, form: form, isToRole: isToRole, sender: sender, said: said, names: names, size: len(send.Body),
		tried: make(chan struct{}), ended: make(chan struct{}),
		send: send, under: rights.Context, outcome: native.SessionSendOutcome{State: native.SessionSendAgain},
	}
	if err := s.sends.takes(m); err != nil {
		return nil, err
	}
	return m, nil
}

func ownCopy[T any](value *T) *T {
	if value == nil {
		return nil
	}
	own := *value
	return &own
}

func (r Rights) scope() (native.CanonicalScope, error) {
	authority, err := native.DecodeRoleRequestAuthority([]byte(r.Authority))
	if err == nil && authority.Scope == nil {
		err = errors.New("they name no scope")
	}
	if err != nil {
		return native.CanonicalScope{}, fmt.Errorf("nativeclient: the session's rights: %w", err)
	}
	return *authority.Scope, nil
}
