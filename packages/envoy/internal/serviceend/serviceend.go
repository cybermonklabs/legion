// Package serviceend says whether another service's pod or Google account has ended, for a program that checks
// that service's platform token by itself. It asks the secrets broker (Cipher), keeps each answer for a short
// time, and goes on by the last answers while Cipher is silent. Its caller verifies the token and finds the
// service in its own list first, so that no stranger causes a question. The token is no part of a question.
package serviceend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	// AnswerWait is how long a question may take, and so the most that it adds to a request.
	AnswerWait = time.Second
	// KeptFor is how long an answer, or the lack of one, stands for the same service, from when the question was
	// sent.
	KeptFor = 6 * time.Second
	// SilenceLimit is how long after the last question that Cipher answered a service is still admitted.
	SilenceLimit = 10 * time.Minute
	// OwnInterval is the time between a program's questions about itself while Cipher answers them.
	OwnInterval = time.Minute
	// TooOldInterval is the time between a program's questions to a Cipher that is too old for them. Each costs that
	// Cipher two refused answers, and its operators are alerted by many of one kind within 15 minutes.
	TooOldInterval = 5 * time.Minute
)

const maxKept = 4096

var (
	// ErrEnded refuses a service whose pod or account the operator has ended.
	ErrEnded = errors.New("the operator has ended the pod or the account of this caller's token")
	// ErrUnanswered refuses a service for now: Cipher has not said for SilenceLimit, or never to this process,
	// whether any service has ended.
	ErrUnanswered = errors.New("it is unknown whether the pod or the account of this caller's token has ended, because Cipher does not say")
	// ErrTooOld is an Asker's answer that Cipher is of a release that does not know the question.
	ErrTooOld = errors.New("this release of Cipher does not know the question whether a service has ended")
)

// Service is what an end names: a pod by its uid, or a Google account by its address. The zero Service is the
// program that asks.
type Service struct {
	Pod     string
	Account string
}

// End is Cipher's answer about a Service. At is the time from which an end counts.
type End struct {
	Ended bool
	At    time.Time
}

// Asker asks Cipher about one service, and returns once ctx ends. Each error but ErrTooOld means that Cipher gave
// no answer.
type Asker interface {
	Ask(ctx context.Context, about Service) (End, error)
}

// Checker judges the services that call one program. A nil Checker is that of a program without a Cipher, and
// refuses nobody.
type Checker struct {
	asker Asker
	clock clock.Clock
	log   *slog.Logger

	mu        sync.Mutex
	questions map[Service]*question
	ends      map[Service]time.Time
	answered  time.Time
	tooOld    bool
	silent    bool
	logged    time.Time
}

type question struct {
	sent     time.Time
	done     chan struct{}
	settled  bool
	answered bool
	tooOld   bool
}

func (q *question) standsFor(about Service) time.Duration {
	if q.tooOld && about == (Service{}) {
		return TooOldInterval
	}
	return KeptFor
}

func New(asker Asker, clk clock.Clock, log *slog.Logger) *Checker {
	return &Checker{asker: asker, clock: clk, log: log, questions: map[Service]*question{}, ends: map[Service]time.Time{}}
}

// Run asks about the program itself at once and then every OwnInterval, every KeptFor while Cipher gives no answer,
// or every TooOldInterval while Cipher is too old, until ctx ends. So a program that no service calls still knows that
// Cipher answers.
func (c *Checker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		c.mu.Lock()
		own := c.questionLocked(ctx, Service{})
		c.mu.Unlock()
		next := KeptFor
		if own != nil {
			if c.await(ctx, own) != nil {
				return
			}
			c.mu.Lock()
			switch {
			case own.tooOld:
				next = TooOldInterval
			case own.answered:
				next = OwnInterval
			}
			next -= c.clock.Now().Sub(own.sent)
			c.mu.Unlock()
		}
		if c.clock.Sleep(ctx, next) != nil {
			return
		}
	}
}

// AnsweredOnce says whether Cipher has answered this process, also as one that is too old for the question.
func (c *Checker) AnsweredOnce() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.answered.IsZero()
}

// Judge answers ErrEnded where service has ended, and ErrUnanswered where Cipher has been silent for too long to
// say. issued is when the issuer made the service's token: an account's end takes each token from that time or
// before, and a pod's end takes them all. The zero Service is a token that names neither: it is refused only
// with ErrUnanswered. A caller asks again before each later step of a long request, and mostly gets the kept answer.
// Until Cipher has shown that it knows the question, Judge asks only about the program itself, however many services
// call.
func (c *Checker) Judge(ctx context.Context, service Service, issued time.Time) error {
	if c == nil {
		return nil
	}
	if c.ended(service, issued) {
		return ErrEnded
	}
	if !c.knowsEnds() {
		if err := c.ask(ctx, Service{}); err != nil {
			return err
		}
	}
	if c.knowsEnds() {
		if err := c.ask(ctx, service); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.endedLocked(service, issued) {
		return ErrEnded
	}
	if c.answered.IsZero() || !c.tooOld && c.clock.Now().Sub(c.answered) >= SilenceLimit {
		return ErrUnanswered
	}
	return nil
}

func (c *Checker) knowsEnds() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.answered.IsZero() && !c.tooOld
}

func (c *Checker) ask(ctx context.Context, about Service) error {
	c.mu.Lock()
	asked := c.questionLocked(ctx, about)
	c.mu.Unlock()
	if asked == nil {
		return nil
	}
	return c.await(ctx, asked)
}

func (c *Checker) ended(service Service, issued time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.endedLocked(service, issued)
}

func (c *Checker) endedLocked(service Service, issued time.Time) bool {
	at, ended := c.ends[service]
	return ended && (service.Pod != "" || !issued.After(at))
}

func (c *Checker) questionLocked(ctx context.Context, about Service) *question {
	now := c.clock.Now()
	kept, asked := c.questions[about]
	if asked && now.Sub(kept.sent) < kept.standsFor(about) {
		return kept
	}
	if !asked && !c.makeRoomLocked(now) {
		return nil
	}
	sent := &question{sent: now, done: make(chan struct{})}
	c.questions[about] = sent
	asking, cancel := c.clock.WithTimeout(context.WithoutCancel(ctx), AnswerWait)
	go func() {
		defer cancel()
		end, err := c.asker.Ask(asking, about)
		c.settle(about, sent, end, err)
	}()
	return sent
}

func (c *Checker) makeRoomLocked(now time.Time) bool {
	if len(c.questions) < maxKept {
		return true
	}
	var oldest Service
	var sent time.Time
	for about, kept := range c.questions {
		switch {
		case now.Sub(kept.sent) >= kept.standsFor(about):
			delete(c.questions, about)
		case !kept.settled:
		case sent.IsZero() || kept.sent.Before(sent):
			oldest, sent = about, kept.sent
		}
	}
	if len(c.questions) < maxKept {
		return true
	}
	if sent.IsZero() {
		return false
	}
	delete(c.questions, oldest)
	return true
}

func (c *Checker) settle(about Service, asked *question, end End, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(asked.done)
	asked.settled = true
	tooOld := errors.Is(err, ErrTooOld)
	if err != nil && !tooOld {
		c.noteSilenceLocked(err)
		return
	}
	asked.answered, asked.tooOld = true, tooOld
	if !asked.sent.Before(c.answered) {
		if tooOld && !c.tooOld {
			c.log.Warn("Cipher is too old to say whether a service has ended, so an ended pod or account is refused only once Cipher is upgraded", "asks_again_every", TooOldInterval)
		}
		c.answered, c.tooOld = asked.sent, tooOld
	}
	if c.silent {
		c.silent = false
		c.log.Info("Cipher says again whether a service has ended")
	}
	if tooOld || !end.Ended || about == (Service{}) {
		return
	}
	if known, ended := c.ends[about]; !ended || end.At.After(known) {
		c.ends[about] = end.At
		c.log.Info("Cipher says that the operator has ended a service", "pod_uid", about.Pod, "account", about.Account, "ended_at", end.At)
	}
}

func (c *Checker) noteSilenceLocked(err error) {
	now := c.clock.Now()
	if c.silent && now.Sub(c.logged) < OwnInterval {
		return
	}
	c.silent, c.logged = true, now
	c.log.Warn("Cipher did not say whether a service has ended", "error", err, "last_answer", c.answered, "refuses_services_after", SilenceLimit)
}

func (c *Checker) await(ctx context.Context, asked *question) error {
	select {
	case <-asked.done:
		return nil
	default:
	}
	over := c.clock.NewTimer(asked.sent.Add(AnswerWait).Sub(c.clock.Now()))
	defer over.Stop()
	select {
	case <-asked.done:
	case <-over.C():
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", ErrUnanswered, context.Cause(ctx))
		}
	}
	return nil
}
