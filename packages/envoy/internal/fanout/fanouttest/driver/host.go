package driver

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type message struct {
	id, mailbox       string
	log, seq, givenAt uint64
	got               time.Time
}

type comeback struct {
	asked, all, receipt time.Time
	isRead              bool
	last                uint64
}

type session struct {
	d       *Driver
	name    string
	changes []change

	turn     sync.Mutex
	isListed bool
	owesEnd  bool
	wasHere  bool
	day      []string

	mu      sync.Mutex
	isLost  bool
	login   *signIn
	rights  nativeclient.Rights
	client  *nativeclient.Session
	mail    nativeclient.SessionMail
	follows []string
	open    []message
	mailbox string
	newest  uint64
	place   uint64
	back    *comeback
}

func newSession(d *Driver, name string) (*session, error) {
	s := &session{d: d, name: name, mail: nativeclient.SessionMail{IsNew: true}}
	if d.cfg.Login != nil {
		return s, nil
	}
	var err error
	s.rights, err = madeRights(name)
	return s, err
}

func (s *session) takes(ctx context.Context, list fanouttest.ReplayList) error {
	s.turn.Lock()
	defer s.turn.Unlock()
	if list.Kind == fanouttest.OwnEndKind {
		s.isListed, s.owesEnd = false, s.wasHere
		if s.isHere() {
			s.stops(true)
		}
		return nil
	}
	s.isListed, s.owesEnd = true, false
	s.follow(list.Topics)
	if s.d.isHere.Load() && !s.isHere() {
		return s.starts(ctx)
	}
	return nil
}

func (s *session) plays(began time.Time) {
	for _, c := range s.changes {
		select {
		case <-time.After(time.Until(began.Add(c.after))):
			s.d.fails(s.takes(s.d.ctx, c.list))
		case <-s.d.ctx.Done():
			return
		}
	}
}

func (s *session) comes(ctx context.Context) error {
	s.turn.Lock()
	defer s.turn.Unlock()
	if s.isHere() || !s.isListed && !s.owesEnd {
		return nil
	}
	if err := s.starts(ctx); err != nil {
		return err
	}
	if s.owesEnd {
		s.stops(true)
	}
	return nil
}

func (s *session) leaves() {
	s.turn.Lock()
	defer s.turn.Unlock()
	if s.isHere() {
		s.stops(false)
	}
}

func (s *session) isHere() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client != nil
}

func (s *session) starts(ctx context.Context) error {
	var login *signIn
	if s.d.cfg.Login != nil {
		var err error
		if login, err = s.signsIn(ctx); err != nil {
			return fmt.Errorf("sign in %s: %w", s.name, err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.login = login
	mail := s.mail
	mail.Changes = slices.Clone(mail.Changes)
	if mail.ListConfirmedAt.IsZero() {
		mail.ListConfirmedAt = time.Now()
	}
	if s.mailbox, s.newest, s.place = "", 0, 0; s.wasHere {
		s.back = &comeback{asked: time.Now()}
		s.d.returning.Add(1)
	}
	client, err := nativeclient.Start(nativeclient.Config{
		Session: s.name, ClientInstanceID: id.New(), Host: s, Rights: s.rights, Dial: s.dial, Presence: presence, Log: s.d.log, Mail: &mail,
	})
	if err != nil {
		go login.ends()
		return err
	}
	s.client, s.wasHere, s.mail.IsNew = client, true, false
	s.d.here.Add(1)
	return nil
}

func presence() native.Presence {
	return native.Presence{Plugin: "driver", PluginVersion: "1", MachineID: "driver", Host: "driver", Dir: "/", Title: "driver", Capabilities: []string{"steer"}}
}

func (s *session) stops(forGood bool) {
	s.mu.Lock()
	client, login := s.client, s.login
	s.mu.Unlock()
	if forGood {
		if err := client.End(context.Background()); err != nil {
			s.hears(time.Now(), "not ended", err.Error())
		}
	} else {
		client.Stop(context.Background())
	}
	login.ends()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mail.ListConfirmedAt = laterOf(s.mail.ListConfirmedAt, client.MailStatus().ListConfirmedAt)
	if forGood {
		s.mail = nativeclient.SessionMail{ListConfirmedAt: s.mail.ListConfirmedAt, PathChangeSaved: s.mail.PathChangeSaved, ProjectRecord: s.mail.ProjectRecord}
		s.day, s.follows, s.owesEnd = nil, nil, false
	}
	for _, m := range s.open {
		s.writes(m, time.Time{})
	}
	s.returns(time.Time{})
	s.client, s.login, s.open = nil, nil, nil
	s.d.here.Add(-1)
}

func (s *session) losesItsTopics() {
	s.turn.Lock()
	defer s.turn.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.wasHere {
		return
	}
	if s.mail.List != nil {
		s.d.signedIn.Add(-1)
	}
	s.mail, s.day, s.follows, s.isLost = nativeclient.SessionMail{}, nil, nil, true
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (s *session) follow(topics []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	known := len(s.mail.Changes)
	for _, topic := range s.day {
		if !slices.Contains(topics, topic) {
			s.wishes(topic, true)
		}
	}
	for _, topic := range topics {
		if !slices.Contains(s.day, topic) {
			s.wishes(topic, false)
		}
	}
	s.day = topics
	if s.client != nil {
		s.client.Change(s.mail.Changes[known:]...)
	}
}

func (s *session) wishes(topic string, ends bool) {
	c := nativeclient.TopicChange{ID: id.New(), Topic: topic, Ends: ends}
	if !ends {
		c.WasFollowed = slices.Contains(s.follows, topic)
		if waits := slices.IndexFunc(s.mail.Changes, func(c nativeclient.TopicChange) bool { return c.Topic == topic }); waits >= 0 {
			c.WasFollowed = s.mail.Changes[waits].WasFollowed
		}
	}
	s.mail.Changes = append(s.mail.Changes, c)
	s.forgets(topic)
	if !ends {
		s.follows = append(s.follows, topic)
	}
}

func (s *session) forgets(topic string) {
	s.follows = slices.DeleteFunc(s.follows, func(t string) bool { return t == topic })
}

func (s *session) hears(at time.Time, word, about string) {
	s.d.record.words.line(s.name, at, word, about)
}

func aboutGap(g native.SessionMailPageGap) string {
	return fmt.Sprintf("%s kind=%s since=%d last_lost=%d", g.GapID, g.Kind, g.Since, g.LastLost)
}

// Give takes one item and answers it at once.
func (s *session) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	got := time.Now()
	switch mail := item.Mail; {
	case mail == nil:
		s.hears(got, "no session mail", item.Role.String())
	case mail.Message != nil:
		m := mail.Message
		s.mu.Lock()
		s.open = append(s.open, message{id: m.Mail.MessageID, mailbox: s.mailbox, log: m.Mail.LogSeq, seq: m.Mail.Seq, givenAt: m.GivenAt, got: got})
		if m.GivenAt == 0 {
			s.newest = max(s.newest, m.Mail.Seq)
		}
		s.hasAll(got)
		s.mu.Unlock()
		s.d.got.Add(1)
	case mail.Unreadable != nil:
		s.hears(got, "unreadable", mail.Unreadable.MessageID)
	case mail.Gap != nil:
		s.hears(got, "gap in the mail", aboutGap(mail.Gap.Gap))
	}
	answer(nativeclient.Handled)
	return nil
}

// Tell writes the word down. Where the sessions sign in, one that wants new rights signs in anew. Else its rights
// never change, and it gets the same ones again.
func (s *session) Tell(w nativeclient.Word) {
	s.hears(time.Now(), string(w.Kind), cmp.Or(w.Reason, w.MessageID, w.Project))
	if w.Kind == nativeclient.WordRightsWanted {
		go s.givesRights()
	}
}

// Save keeps news as SessionMailHost asks.
func (s *session) Save(_ context.Context, news nativeclient.SessionNews, stored func(error)) {
	at := time.Now()
	s.mu.Lock()
	s.keeps(news)
	s.mu.Unlock()
	for _, r := range news.Refused {
		s.hears(at, "topic refused", r.Topic+" "+r.Reason)
	}
	for _, n := range news.TakenOff {
		s.hears(at, "topic taken off", n.Topic+" "+n.Reason)
	}
	if news.FollowsGone {
		s.hears(at, "topics gone", "")
	}
	if news.Gap != nil {
		s.hears(at, "gap with the list", aboutGap(news.Gap.Gap))
	}
	for _, m := range news.Missing {
		s.hears(at, "mail can be missing", m.Project)
	}
	stored(nil)
}

func (s *session) keeps(news nativeclient.SessionNews) {
	isOver := func(c nativeclient.TopicChange) bool {
		return slices.Contains(news.Answered, c.ID) || !c.Ends && c.WasFollowed && slices.ContainsFunc(news.TakenOff, func(n nativeclient.TopicNotice) bool {
			return n.Topic == c.Topic && n.Reason != "changed_elsewhere"
		})
	}
	s.mail.Changes = slices.DeleteFunc(slices.Concat(news.Changes, s.mail.Changes), isOver)
	if news.List != nil {
		if s.mail.List == nil {
			s.d.signedIn.Add(1)
		}
		s.mail.List = news.List
	}
	s.mail.ListWasAsked = (s.mail.ListWasAsked || news.ListWasAsked) && !news.ListAskIsOver
	s.mail.PathChangeSaved = cmp.Or(news.PathChangeSaved, s.mail.PathChangeSaved)
	s.mail.ProjectRecord = cmp.Or(news.ProjectRecord, s.mail.ProjectRecord)
	for _, r := range news.Refused {
		s.forgets(r.Topic)
	}
	for _, n := range news.TakenOff {
		s.forgets(n.Topic)
	}
	for _, n := range news.TakenOn {
		s.forgets(n.Topic)
		s.follows = append(s.follows, n.Topic)
		for i := range s.mail.Changes {
			c := &s.mail.Changes[i]
			c.WasFollowed = c.WasFollowed && (c.Topic != n.Topic || c.Ends)
		}
	}
	s.isLost = s.isLost && news.List == nil && !news.FollowsGone
	if news.FollowsGone {
		s.follows = nil
		if s.mail.List != nil {
			s.mail.List = &nativeclient.SavedList{At: s.mail.List.At}
		}
	}
}

// WholeList names each topic that the day gives the session, as a change without an answer.
func (s *session) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	s.mu.Lock()
	var all []nativeclient.TopicChange
	for _, topic := range s.follows {
		at := slices.IndexFunc(s.mail.Changes, func(c nativeclient.TopicChange) bool { return c.Topic == topic && !c.Ends })
		if at < 0 {
			at = len(s.mail.Changes)
			s.mail.Changes = append(s.mail.Changes, nativeclient.TopicChange{ID: id.New(), Topic: topic, WasFollowed: true})
		}
		all = append(all, s.mail.Changes[at])
	}
	isKnown := !s.isLost
	s.mu.Unlock()
	answer(all, isKnown, nil)
}

func (s *session) writes(m message, receipt time.Time) {
	s.d.record.messages.line(s.name, m.log, m.got, receipt, m.id, m.seq)
}

func (s *session) hasAll(at time.Time) {
	if b := s.back; b != nil && b.isRead && b.all.IsZero() && s.newest >= b.last {
		b.all = at
	}
}

func (s *session) returns(receipt time.Time) {
	if b := s.back; b != nil {
		s.d.record.returns.line(s.name, b.asked, b.all, receipt)
		s.back = nil
		s.d.returning.Add(-1)
	}
}

func (s *session) paged(page native.SessionMailPage, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.back
	if s.mailbox != page.MailboxID {
		s.mailbox, s.newest, s.place = page.MailboxID, 0, 0
		if b != nil {
			b.isRead, b.last = false, 0
		}
	}
	if b == nil || b.isRead {
		return
	}
	for _, c := range page.Copies {
		if c.Session == s.name && c.Fault == "" && c.Kind != native.SessionMailCopyKindProjectRemoved {
			b.last = max(b.last, c.Seq)
		}
	}
	b.isRead = !page.More && page.MoreMailboxes == 0 && page.RetryAfterMs == 0
	s.hasAll(at)
	switch {
	case !b.isRead || s.place < b.last:
	case b.last == 0:
		s.returns(time.Time{})
	default:
		b.all = b.receipt
		s.returns(b.receipt)
	}
}

func (s *session) receipted(places native.SessionPlaces, again []native.SessionGivenID, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	place := places.Places[s.name].Seq
	s.open = slices.DeleteFunc(s.open, func(m message) bool {
		isIn := m.givenAt == 0 && m.mailbox == places.MailboxID && m.seq <= place || slices.ContainsFunc(again, func(id native.SessionGivenID) bool {
			return id.GivenAt == m.givenAt && id.Session == s.name && m.seq <= id.Seq
		})
		if isIn {
			s.writes(m, at)
		}
		return isIn
	})
	if places.MailboxID != s.mailbox || place <= s.place {
		return
	}
	s.place = place
	if b := s.back; b != nil {
		if b.receipt = at; b.isRead && s.place >= b.last {
			b.all = cmp.Or(b.all, at)
			s.returns(at)
		}
	}
}
