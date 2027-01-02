// Package holdermailtest stands in for the role service with the mailbox of one role in memory.
package holdermailtest

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Service answers the calls of a listener. A test sets its fields before the first call, and later
// within Does.
//
// Session holds the role with Epoch, and an Epoch of 0 says that the service has lost its leases. A
// Silent service answers no call but Holders, and an Unsettled one answers that nobody can say now.
// ClaimedItself says that the session's own process has claimed the role at the service: a listener gets
// no page for it any more, and its receipts still count.
// While it is Halfway, the end of a copy begins and is not done: the service answers that nobody can say
// now, and shows the copy on no page any more.
// A session sees the copy Hidden only with rights in the project OTHER, and nobody can judge the copy
// Unjudged. During runs once, after the
// next page is read and before it is answered.
type Service struct {
	mu sync.Mutex

	Session string
	Epoch   uint64

	Copies   []native.RoleMailCopy
	GapAt    uint64
	PageSize int
	HeldBy   []native.RoleHeldBy

	Silent        bool
	Unsettled     bool
	ClaimedItself bool
	Halfway       bool

	Hidden   string
	Unjudged string

	During func()

	begun      []string
	asked      []uint64
	looked     []int
	receipts   []string
	refusals   []string
	listed     []string
	unanswered int
}

// New is a service whose role is held by session with epoch.
func New(session string, epoch uint64) *Service {
	return &Service{Session: session, Epoch: epoch, PageSize: 100}
}

// Keeps puts a message into the mailbox.
func (s *Service) Keeps(seq uint64, id, body, origin string) {
	s.Does(func() {
		s.Copies = append(s.Copies, native.RoleMailCopy{Copy: id, Seq: seq, Body: body, OriginSubject: origin})
	})
}

// Does changes the service between two calls.
func (s *Service) Does(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// Asked is the place from which each answered page was read.
func (s *Service) Asked() []uint64 { return said(s, &s.asked) }

// Looked is the number of copies that each answered page looked at.
func (s *Service) Looked() []int { return said(s, &s.looked) }

// Receipts names each copy that got a receipt.
func (s *Service) Receipts() []string { return said(s, &s.receipts) }

// Refusals names each copy that was refused, with the kind of its reason.
func (s *Service) Refusals() []string { return said(s, &s.refusals) }

// Unanswered is the number of calls that a Silent service left without an answer.
func (s *Service) Unanswered() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unanswered
}

// Listed is the place from which the holders were asked for each time.
func (s *Service) Listed() []string { return said(s, &s.listed) }

func said[T any](s *Service, list *[]T) []T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(*list)
}

func (s *Service) refuses(ctx context.Context, by native.VerifiedDelegatedCaller, held native.HeldRole) (string, error) {
	switch {
	case s.Silent:
		s.unanswered++
		s.mu.Unlock()
		<-ctx.Done()
		s.mu.Lock()
		return "", ctx.Err()
	case s.Unsettled:
		return native.RoleCatchupResultUnavailable, nil
	case s.Epoch == 0:
		return native.RoleCatchupResultClaimAgain, nil
	case by.Session != s.Session || held.HolderEpoch != s.Epoch:
		return native.RoleCatchupResultSuperseded, nil
	}
	return "", nil
}

// Catchup answers a page of the mailbox.
func (s *Service) Catchup(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleCatchupRequest) (native.RoleCatchupAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if refused, err := s.refuses(ctx, by, ask.HeldRole); refused != "" || err != nil {
		return native.RoleCatchupAnswer{Result: refused, RetryAfterMs: 1000}, err
	}
	if s.ClaimedItself {
		return native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded}, nil
	}
	s.asked = append(s.asked, ask.After)
	page := native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: ask.After, GapAt: s.GapAt}
	defer func() {
		if during := s.During; during != nil {
			s.During = nil
			during()
		}
	}()
	most, looked := s.PageSize, 0
	if ask.Limit > 0 {
		most = min(most, int(ask.Limit))
	}
	for _, c := range s.Copies {
		if c.Seq <= ask.After {
			continue
		}
		if looked == most {
			page.More = true
			break
		}
		looked++
		if c.Copy == s.Unjudged {
			if page.Next == ask.After {
				return native.RoleCatchupAnswer{Result: native.RoleCatchupResultUnavailable, RetryAfterMs: 1000}, nil
			}
			page.More = true
			break
		}
		if !slices.Contains(s.begun, c.Copy) && (c.Copy != s.Hidden || slices.Contains(by.Scope.Projects, "OTHER")) {
			page.Copies = append(page.Copies, c)
		}
		page.Next = c.Seq
	}
	s.looked = append(s.looked, looked)
	return page, nil
}

func (s *Service) end(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleReceiptRequest, ended *[]string, word string) (native.RoleEndAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if refused, err := s.refuses(ctx, by, ask.HeldRole); refused != "" || err != nil {
		return native.RoleEndAnswer{Result: refused, RetryAfterMs: 1000}, err
	}
	if ask.Copy == s.Unjudged {
		return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: 1000}, nil
	}
	if s.Halfway {
		s.begun = append(s.begun, ask.Copy)
		return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: 1000}, nil
	}
	*ended = append(*ended, word)
	s.Copies = slices.DeleteFunc(s.Copies, func(c native.RoleMailCopy) bool { return c.Copy == ask.Copy && c.Seq == ask.Seq })
	return native.RoleEndAnswer{Result: native.RoleEndResultDone}, nil
}

// Receipt ends a copy that its holder has taken.
func (s *Service) Receipt(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleReceiptRequest) (native.RoleEndAnswer, error) {
	defer time.Sleep(300 * time.Millisecond)
	return s.end(ctx, by, ask, &s.receipts, ask.Copy)
}

// Refuse ends a copy that its holder cannot take.
func (s *Service) Refuse(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleRefuseRequest) (native.RoleEndAnswer, error) {
	return s.end(ctx, by, ask.RoleReceiptRequest, &s.refusals, ask.Copy+" "+ask.Reason.Kind)
}

// Holders answers HeldBy, one holder a page.
func (s *Service) Holders(_ context.Context, ask native.RoleHoldersRequest) (native.RoleHoldersAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listed = append(s.listed, ask.After)
	if s.Unsettled {
		return native.RoleHoldersAnswer{Result: native.RoleHoldersResultUnavailable, RetryAfterMs: 1000}, nil
	}
	at := 0
	if ask.After != "" {
		at, _ = strconv.Atoi(ask.After)
	}
	answer := native.RoleHoldersAnswer{Result: native.RoleHoldersResultPage}
	if at < len(s.HeldBy) {
		answer.Holders = s.HeldBy[at : at+1]
	}
	if at+1 < len(s.HeldBy) {
		answer.Next = strconv.Itoa(at + 1)
	}
	return answer, nil
}
