package notice

import (
	"container/heap"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	firstLook  = 60 * time.Second
	lookAgain  = 60 * time.Second
	retryAfter = 5 * time.Second
)

const giveUpAfter = 10 * time.Minute

type kind string

const (
	look   kind = "look"
	wake   kind = "wake"
	direct kind = "direct wake"
	ready  kind = "ready"
)

const notQueued = -1

type task struct {
	kind      kind
	session   string
	project   string
	at        time.Time
	since     time.Time
	index     int
	cause     Copy
	list      native.FanoutListID
	messageID string
	accepted  []string
	hasEnded  bool
	hasNews   bool
}

type unread struct {
	look  *task
	wake  *task
	woken string
}

func (u *unread) isWoken(session string) bool {
	return u.woken == session || u.wake != nil && u.wake.session == session
}

type schedule struct {
	border          time.Time
	unread          map[string]*unread
	owed            map[string]*task
	held            map[string]*task
	queue           queue
	place           uint64
	hasPassedBorder bool
}

func newSchedule(border time.Time) *schedule {
	return &schedule{border: border, unread: map[string]*unread{}, owed: map[string]*task{}, held: map[string]*task{}}
}

func (s *schedule) next() (time.Time, bool) {
	if len(s.queue) == 0 {
		return time.Time{}, false
	}
	return s.queue[0].at, true
}

func (s *schedule) due(now time.Time) []*task {
	var due []*task
	for len(s.queue) > 0 && !s.queue[0].at.After(now) {
		t := heap.Pop(&s.queue).(*task)
		t.hasNews = false
		due = append(due, t)
	}
	return due
}

func (s *schedule) plan(t *task, at time.Time) {
	t.at = at
	if t.index == notQueued {
		heap.Push(&s.queue, t)
		return
	}
	heap.Fix(&s.queue, t.index)
}

func (s *schedule) drop(t *task) {
	if t.index != notQueued {
		heap.Remove(&s.queue, t.index)
	}
}

func (s *schedule) waits(now time.Time, c Copy) {
	of := s.unread[c.Session]
	if of == nil {
		of = &unread{look: &task{kind: look, session: c.Session, index: notQueued}}
		s.unread[c.Session] = of
		s.plan(of.look, now.Add(firstLook))
	}
	of.look.cause, of.look.hasNews = c, true
}

// wakeWithoutList names the wake by its message, so the stream drops the one that a new owner sends again. The
// log's identity stays out of the name, because it also changes where only the mailboxes were recovered.
func (s *schedule) wakeWithoutList(now time.Time, c Copy, storedAt int64) {
	s.plan(&task{kind: direct, session: c.Session, index: notQueued, cause: c, since: now,
		messageID: fmt.Sprintf("legion.wake.fanout.%s.%d.%d", c.Session, c.LogSeq, storedAt)}, now)
}

func (s *schedule) nothingWaits(now time.Time, session string) {
	of := s.unread[session]
	if of == nil {
		return
	}
	delete(s.unread, session)
	s.drop(of.look)
	s.endWake(now, of.wake)
}

func (s *schedule) endWake(now time.Time, t *task) {
	if t == nil {
		return
	}
	t.hasEnded = true
	if t.index != notQueued {
		s.plan(t, now)
	}
}

func (s *schedule) looked(now time.Time, t *task, found seen) *task {
	of := s.unread[t.session]
	if of == nil || of.look != t {
		return nil
	}
	if found.isRead && !t.hasNews {
		s.nothingWaits(now, t.session)
		return nil
	}
	s.plan(t, now.Add(lookAgain))
	if !found.isAbsent {
		of.woken = ""
		return nil
	}
	if of.isWoken(found.session) {
		of.woken = found.session
		return nil
	}
	if !found.hasProject {
		return nil
	}
	s.endWake(now, of.wake)
	of.woken = found.session
	of.wake = &task{kind: wake, session: found.session, project: found.project, index: notQueued, cause: t.cause,
		messageID: "legion.wake.fanout." + found.session + "." + id.New()}
	return of.wake
}

func (s *schedule) oweReady(now time.Time, session string, list native.FanoutListID) *native.FanoutListID {
	if before := s.owed[session]; before != nil {
		s.drop(before)
	}
	t := &task{kind: ready, session: session, index: notQueued, list: list,
		messageID: "legion.ready.fanout." + session + "." + list.WriteID}
	s.owed[session], s.held[session] = t, t
	s.release(now)
	return &list
}

func (s *schedule) passed(now time.Time, logSeq uint64, storedAt int64) {
	s.place = logSeq
	s.hasPassedBorder = s.hasPassedBorder || !s.border.IsZero() && !time.Unix(0, storedAt).Before(s.border)
	s.release(now)
}

func (s *schedule) release(now time.Time) {
	if !s.hasPassedBorder {
		return
	}
	for session, t := range s.held {
		if t.list.LogSeq <= s.place {
			delete(s.held, session)
			s.plan(t, now)
		}
	}
}

func (s *schedule) forget(now time.Time, session string) {
	s.nothingWaits(now, session)
	if t := s.owed[session]; t != nil {
		delete(s.owed, session)
		delete(s.held, session)
		s.drop(t)
	}
}

func (s *schedule) isOwed(t *task) bool {
	if t.kind == ready {
		return s.owed[t.session] == t
	}
	return !t.hasEnded
}

func (s *schedule) sent(now time.Time, t *task, isAccepted bool) {
	switch {
	case !s.isOwed(t):
	case !isAccepted:
		s.plan(t, now.Add(retryAfter))
	case t.kind == wake:
		s.unread[t.cause.Session].wake = nil
	case t.kind == ready:
		delete(s.owed, t.session)
	}
}

func (s *schedule) dropWake(t *task) {
	if t.hasEnded {
		return
	}
	t.hasEnded = true
	of := s.unread[t.cause.Session]
	of.wake, of.woken = nil, ""
}

type queue []*task

func (q queue) Len() int           { return len(q) }
func (q queue) Less(i, j int) bool { return q[i].at.Before(q[j].at) }

func (q queue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}

func (q *queue) Push(added any) {
	t := added.(*task)
	t.index = len(*q)
	*q = append(*q, t)
}

func (q *queue) Pop() any {
	last := len(*q) - 1
	t := (*q)[last]
	(*q)[last] = nil
	*q = (*q)[:last]
	t.index = notQueued
	return t
}
