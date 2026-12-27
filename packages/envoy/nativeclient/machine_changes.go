package nativeclient

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrContextLeaving ends a Follow, an Unfollow or a HoldRole of a context a scope change stops:
// that context takes no change and no hold, and retires.
var ErrContextLeaving = errors.New("nativeclient: the context is leaving in a scope change")

// TopicsRefused is the final refusal of a Follow or an Unfollow: catch-up refused it with Refusal,
// which no retry changes, and the follows the session holds stay as they were.
type TopicsRefused struct {
	Refusal listenerwire.CatchupRefusal
}

func (e *TopicsRefused) Error() string {
	return fmt.Sprintf("nativeclient: the catch-up service refused the topic change: %s", e.Refusal.Code)
}

// ServiceRefused is a terminal NATS Services 400 answer to registration or retirement.
type ServiceRefused struct {
	Code string
}

func (e *ServiceRefused) Error() string {
	return "nativeclient: the catch-up service refused the context change: " + e.Code
}

type topicChange struct {
	ticket uint64
	verb   listenerwire.CatchupVerb
	topics []string
	change string
	id     string
	hold   bool
	// recheck holds the next attempt until a tail check sent after a retired or unknown refusal.
	recheck      bool
	handleTicket uint64
}

// refusal is why context id takes no follow, unfollow or hold of a role, nil where it takes them:
// the session holds no such context, the service refused its registration for good, the session is
// ending, or a scope change stops the context.
func (m *Machine) refusal(id string) error {
	switch c := m.contexts[id]; {
	case c == nil:
		return fmt.Errorf("nativeclient: the session holds no context %s", id)
	case c.reg != nil && c.reg.failed != nil:
		return c.reg.failed
	case m.ending:
		return ErrEnding
	case c.leaving():
		return ErrContextLeaving
	}
	return nil
}

func topicChangeError(in ChangeTopics) error {
	switch {
	case in.Verb != listenerwire.CatchupVerbFollow && in.Verb != listenerwire.CatchupVerbUnfollow:
		return fmt.Errorf("nativeclient: %q is no topic change", in.Verb)
	case len(in.Topics) == 0:
		return errors.New("nativeclient: a topic change names no topic")
	}
	return nil
}

func (m *Machine) takeTopics(now time.Time, in ChangeTopics) {
	err := m.refusal(in.Context)
	if err == nil {
		err = topicChangeError(in)
	}
	if err != nil {
		m.emit(TopicsChanged{Context: in.Context, Ticket: in.Ticket, Err: err})
		return
	}
	c := m.contexts[in.Context]
	c.changes = append(c.changes, &topicChange{ticket: in.Ticket, verb: in.Verb, topics: slices.Clone(in.Topics), handleTicket: in.HandleTicket})
	m.sendChange(c, now)
	// A Handle's unfollow can come after its context's challenge, and only its arrival lets that
	// challenge's report overlap the Handle.
	m.recover(c, now)
}

func (m *Machine) sendChange(c *contextState, now time.Time) {
	if len(c.changes) == 0 || m.ending || c.leaving() || !c.subscribed || !c.registered && !c.registrationAnswered() {
		return
	}
	ch := c.changes[0]
	if ch.id != "" || ch.hold || ch.recheck {
		return
	}
	change, ok := m.changeID(c, ch.change)
	if !ok {
		ch.hold = true
		m.arm(c, TimerChange, now.Add(m.periods.Retry))
		return
	}
	ch.change, ch.id = change, m.newRequestID()
	if ch.verb == listenerwire.CatchupVerbFollow {
		m.emit(SendFollow{Context: c.id, Request: listenerwire.CatchupFollowRequest{RequestID: ch.id, Change: ch.change, Topics: slices.Clone(ch.topics)}})
	} else {
		m.emit(SendUnfollow{Context: c.id, Request: listenerwire.CatchupUnfollowRequest{RequestID: ch.id, Change: ch.change, Topics: slices.Clone(ch.topics)}})
	}
	m.arm(c, TimerChange, now.Add(m.periods.CatchupAnswer))
}

// registrationAnswered says the answer of the context's registration, the registration in force,
// waits in its notices to be admitted, and no challenge taken since waits for its acknowledgement.
func (c *contextState) registrationAnswered() bool {
	if c.challenge != nil && !c.challenge.acked {
		return false
	}
	for _, n := range c.notices {
		if n.kind == noticeRegistered {
			return true
		}
	}
	return false
}

func (m *Machine) topicsAnswer(c *contextState, now time.Time, verb listenerwire.CatchupVerb, requestID string, commit *native.ContextCommitAnswer, ref *listenerwire.CatchupRefusal, err error) {
	var ch *topicChange
	if len(c.changes) > 0 {
		ch = c.changes[0]
	}
	if ch == nil || ch.id == "" || ch.id != requestID || ch.verb != verb {
		m.count(c, CountStaleAnswer, string(verb))
		return
	}
	ch.id = ""
	m.disarm(c, TimerChange)
	switch {
	case err != nil:
		m.count(c, CountRefusal, refusedWord(err))
		m.endChange(c, nil, err)
	case ref == nil && commit != nil:
		c.topics = appliedTopics(c.topics, ch)
		m.endChange(c, commit, nil)
	case ref != nil && gone(ref.Code):
		ch.recheck = true
		m.recheck(c, now)
	case ref != nil && !retryable(ref.Code):
		m.count(c, CountRefusal, string(ref.Code))
		m.endChange(c, nil, &TopicsRefused{Refusal: *ref})
	default:
		ch.hold = true
		m.arm(c, TimerChange, now.Add(m.refusalWait(c, ref)))
	}
}

func appliedTopics(held []string, ch *topicChange) []string {
	if ch.verb == listenerwire.CatchupVerbFollow {
		for _, topic := range ch.topics {
			if !slices.Contains(held, topic) {
				held = append(held, topic)
			}
		}
		return held
	}
	return slices.DeleteFunc(held, func(topic string) bool { return slices.Contains(ch.topics, topic) })
}

// endChange ends the context's first change: its attempt in flight goes with it (DropChange), and
// TopicsChanged tells its caller the end.
func (m *Machine) endChange(c *contextState, commit *native.ContextCommitAnswer, err error) {
	ch := c.changes[0]
	c.changes = c.changes[1:]
	if ch.id != "" {
		m.dropChange(c, ch.verb, ch.id)
	}
	m.emit(TopicsChanged{Context: c.id, Ticket: ch.ticket, Commit: commit, Err: err})
}

// dropChange ends attempt id of a registration, follow or unfollow (verb) that the machine ended
// while it was in flight: the driver sends none of its remaining bodies.
func (m *Machine) dropChange(c *contextState, verb listenerwire.CatchupVerb, id string) {
	m.emit(DropChange{Context: c.id, Verb: verb, RequestID: id})
}

func (m *Machine) endChanges(c *contextState, err error) {
	m.disarm(c, TimerChange)
	for len(c.changes) > 0 {
		m.endChange(c, nil, err)
	}
}

func gone(code listenerwire.CatchupRefusalCode) bool {
	return code == listenerwire.CatchupRefusalRetired || code == listenerwire.CatchupRefusalUnknown
}

// refusedWord is the word of a terminal answer to a change, a NATS Services error's
// (ServiceRefused, TopicsRefused), for CountRefusal's detail, and err's text for any other error.
func refusedWord(err error) string {
	var service *ServiceRefused
	if errors.As(err, &service) {
		return service.Code
	}
	var topics *TopicsRefused
	if errors.As(err, &topics) {
		return string(topics.Refusal.Code)
	}
	return err.Error()
}

// recheck asks for the tail check that decides a retired or unknown refusal: the refusal names no
// state the host can report, and the check's challenge does (challenged). A tail request already
// in flight went before the refusal, so only its challenge decides it; its result is followed by
// another check (tailAnswer).
func (m *Machine) recheck(c *contextState, now time.Time) {
	c.recheckOwed = true
	if c.tail == nil {
		m.sendTail(c, now, tailRecheck)
	}
}

// rechecked takes a registered answer to the recheck: another instance of the session registered
// the context again and reported its gap, so the change or retirement goes again with no report.
func (m *Machine) rechecked(c *contextState) {
	if len(c.changes) > 0 {
		c.changes[0].recheck = false
	}
	if rt := c.retiring; rt != nil {
		rt.recovering = false
	}
}

func contextRefusal(ref *native.ContextRefusal) *listenerwire.CatchupRefusal {
	if ref == nil {
		return nil
	}
	return &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalCode(ref.Refused), RetryAfterMs: &ref.RetryAfterMs}
}

func (m *Machine) partStored(c *contextState, now time.Time, in ContextPartStored) {
	var timer TimerKind
	switch in.Verb {
	case listenerwire.CatchupVerbRegister:
		if c.reg == nil || !c.reg.pending || c.reg.id != in.RequestID {
			return
		}
		timer = TimerRegistration
	case listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow:
		if len(c.changes) == 0 || c.changes[0].id != in.RequestID || c.changes[0].verb != in.Verb {
			return
		}
		timer = TimerChange
	default:
		return
	}
	m.arm(c, timer, now.Add(m.periods.CatchupAnswer))
}
