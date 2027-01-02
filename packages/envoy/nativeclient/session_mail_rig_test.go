package nativeclient_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const (
	topicOne   = "notifications.acme.one"
	topicTwo   = "notifications.acme.two"
	topicThree = "notifications.acme.three"
)

type mailRequest struct {
	At        time.Time
	Verb      string
	Authority string
	Conn      int
	list      native.SessionListRequest
	mail      native.SessionMailRequest
	receipt   native.SessionReceiptRequest
	refuse    native.SessionRefuseRequest
	one       native.SessionReadOneRequest
	beat      native.HeartbeatRequest
	id        string
}

type mailTreatment struct {
	loseRequest, loseAnswer, twice bool
	delay, answerDelay             time.Duration
	answer                         func(q mailRequest) []byte
}

type parcel struct {
	copy    native.SessionMailCopy
	hidden  bool
	refused bool
}

type inheritedBox struct {
	parcels []native.SessionMailCopy
	place   native.SessionPlace
	isLate  bool
}

func (b *inheritedBox) isOver() bool { return !b.isLate && b.place.Seq >= b.newest() }

func (b *inheritedBox) newest() uint64 {
	if len(b.parcels) == 0 {
		return 0
	}
	return b.parcels[len(b.parcels)-1].Seq
}

type readService struct {
	t       testing.TB
	roles   *service
	session string

	mu        sync.Mutex
	log       string
	store     string
	list      *native.SessionList
	under     string
	lists     uint64
	lastWrite string
	refused   map[string]string
	later     map[string]time.Duration
	parcels   []*parcel
	seq       uint64
	gaps      []native.SessionMailPageGap
	place     native.SessionPlace
	handled   *native.SessionHandled
	pageMost  int
	behind    uint64
	liveDead  bool
	unknown   time.Duration
	path      string
	names     bool
	answerGap *native.SessionMailPageGap
	added     []string
	presence  map[string]bool
	requests  []mailRequest
	treat     func(q mailRequest, n int) *mailTreatment
	conn      *mailConnection
	replaced  map[string]native.SessionReplaced
	inherited map[string]*inheritedBox
	again     *stretchGivenAgain
	sees      []string
	hides     bool
	events    map[uint64]native.SessionReadOneResult
}

type stretchGivenAgain struct{ givenAt, next, to uint64 }

func newReadService(t testing.TB, roles *service) *readService {
	return &readService{t: t, roles: roles, session: mySession, log: "l1", store: "m1", lists: 100, refused: map[string]string{}, later: map[string]time.Duration{}, pageMost: 100, presence: map[string]bool{}}
}

type mailConnection struct {
	at time.Time
	*connection
	s      *readService
	rights nativeclient.Rights
	events nativeclient.Events
	number int

	mu   sync.Mutex
	live time.Time
}

func (s *readService) dial(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	c, err := s.roles.dial(ctx, rights, events)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn = &mailConnection{at: time.Now(), connection: c.(*connection), s: s, rights: rights, events: events, number: s.roles.conns}
	return s.conn, nil
}

func (c *mailConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	if !strings.HasPrefix(subject, native.CatchupPrefix) {
		return c.connection.Send(subject, header, body, id)
	}
	select {
	case <-c.over:
		return nil, errClosed
	default:
	}
	s, p := c.s, &pending{c: c.connection, answer: make(chan []byte, 1)}
	verb := strings.Split(subject, ".")[3]
	if want, err := native.SessionServiceSubject(verb, s.session, c.rights.Context); err != nil || subject != want {
		s.t.Errorf("a %s goes out on %s, want %s (%v)", verb, subject, want, err)
	}
	q := s.read(verb, body)
	q.Conn, q.Authority = c.number, header.Get(native.RoleAuthorityHeader)
	if q.id != id {
		s.t.Errorf("the answer to the %s %s is awaited under the id %s", verb, q.id, id)
	}
	if verb != native.HeartbeatVerb && q.Authority != c.rights.Authority {
		s.t.Errorf("a %s states the rights %q on a connection under %q", verb, q.Authority, c.rights.Authority)
	}
	how := s.arrives(q)
	if how.loseRequest {
		return p, nil
	}
	time.AfterFunc(lag+how.delay, func() {
		s.mu.Lock()
		var raw []byte
		if how.answer != nil {
			raw = how.answer(q)
		} else {
			raw = s.serve(q, c.rights)
		}
		s.mu.Unlock()
		if how.loseAnswer {
			return
		}
		deliver := func() {
			select {
			case p.answer <- raw:
			default:
			}
		}
		time.AfterFunc(lag+how.answerDelay, deliver)
		if how.twice {
			time.AfterFunc(2*lag, deliver)
		}
	})
	return p, nil
}

func (s *readService) read(verb string, body []byte) mailRequest {
	q := mailRequest{At: time.Now(), Verb: verb}
	var err error
	switch verb {
	case native.HeartbeatVerb:
		q.beat, err = native.DecodeHeartbeatRequest(body, s.session)
		q.id = q.beat.RequestID
		if q.beat.MailFault != "" {
			err = errors.New(q.beat.MailFault)
		}
	case native.SessionCallVerbList:
		q.list, err = native.DecodeSessionListRequest(body)
		q.id = q.list.RequestID
	case native.SessionCallVerbMail:
		q.mail, err = native.DecodeSessionMailRequest(body)
		q.id = q.mail.RequestID
	case native.SessionCallVerbReceipt:
		q.receipt, err = native.DecodeSessionReceiptRequest(body)
		q.id = q.receipt.RequestID
	case native.SessionCallVerbRefuse:
		q.refuse, err = native.DecodeSessionRefuseRequest(body)
		q.id = q.refuse.RequestID
	case native.SessionCallVerbRead:
		q.one, err = native.DecodeSessionReadOneRequest(body)
		q.id = q.one.RequestID
	default:
		err = errors.New("no such call")
	}
	if err != nil {
		s.t.Errorf("a %s cannot be read: %v: %s", verb, err, body)
	}
	return q
}

func (s *readService) arrives(q mailRequest) mailTreatment {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 1
	for _, before := range s.requests {
		if before.Verb == q.Verb {
			n++
		}
		if before.id == q.id {
			s.t.Errorf("a %s has the id of the %s from %s", q.Verb, before.Verb, before.At)
		}
	}
	s.requests = append(s.requests, q)
	if len(s.requests) == mostRequests {
		s.t.Errorf("%d requests went out, the last one a %s: something goes round without a pause", mostRequests, q.Verb)
	}
	if len(s.requests) >= mostRequests {
		return mailTreatment{loseRequest: true}
	}
	if s.treat != nil {
		if how := s.treat(q, n); how != nil {
			return *how
		}
	}
	return mailTreatment{}
}

func refuses(code string, wait time.Duration) func(q mailRequest) []byte {
	return func(q mailRequest) []byte {
		r := &native.SessionCallRefusal{Code: code, RetryAfterMs: uint64(wait.Milliseconds())}
		switch q.Verb {
		case native.SessionCallVerbList:
			return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: q.id, Refusal: r}))
		case native.SessionCallVerbMail:
			return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Refusal: r}))
		case native.SessionCallVerbReceipt:
			return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: q.id, Refusal: r}))
		case native.SessionCallVerbRefuse:
			return must(native.EncodeSessionRefuseAnswer(native.SessionCallAnswer[native.SessionRefuseResult]{RequestID: q.id, Refusal: r}))
		case native.SessionCallVerbRead:
			return must(native.EncodeSessionReadOneAnswer(native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: q.id, Refusal: r}))
		}
		if code != native.SessionCallRefusalUnavailable {
			return must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: q.id, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}}))
		}
		return beatAnswer(q, native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: r.RetryAfterMs})
	}
}

func tryAgain(wait time.Duration) func(q mailRequest) []byte {
	return refuses(native.SessionCallRefusalUnavailable, wait)
}

func malformed(q mailRequest) []byte { return refuses(native.SessionCallRefusalBadRequest, 0)(q) }

func unreadable(q mailRequest) []byte {
	return []byte(`{"request_id":"` + q.id + `","result":{"a later form":1}}`)
}

func beatAnswer(q mailRequest, mail native.HeartbeatMail) []byte {
	return must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: q.id, Presence: native.HeartbeatPresenceStands, Mail: &mail}))
}

func (s *readService) serve(q mailRequest, rights nativeclient.Rights) []byte {
	named := cmp.Or(q.mail.MailboxID, q.receipt.MailboxID, q.refuse.MailboxID)
	if at := q.one.Copy; at != nil {
		named = at.MailboxID
	}
	if named != "" && named != s.store {
		return names(q, s.store)
	}
	s.sees = rights.Projects
	switch q.Verb {
	case native.SessionCallVerbList:
		return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: q.id, Result: s.states(q.list, rights)}))
	case native.SessionCallVerbMail:
		return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: s.givesAgain(s.page(q.mail))}))
	case native.SessionCallVerbReceipt:
		if at, named := q.receipt.Places[s.session]; named && at.Seq > s.place.Seq {
			s.place = at
		}
		places := map[string]native.SessionPlace{s.session: s.at(s.place)}
		for session, b := range s.inherited {
			if at, named := q.receipt.Places[session]; named && at.Seq > b.place.Seq {
				b.place = at
			}
			if !b.isOver() {
				places[session] = s.at(b.place)
			}
		}
		if q.receipt.Handled != nil {
			s.handled = q.receipt.Handled
		}
		for _, id := range q.receipt.GivenAgain {
			if a := s.again; a != nil && a.givenAt == id.GivenAt && id.Session == s.session {
				if a.next = max(a.next, id.Seq+1); a.next > a.to {
					s.again = nil
				}
			}
		}
		s.gaps = slices.DeleteFunc(s.gaps, func(g native.SessionMailPageGap) bool {
			return slices.Contains(q.receipt.Gaps, native.SessionGapID{Session: g.Session, GapID: g.GapID})
		})
		return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: q.id, Result: &native.SessionPlaces{
			MailboxID: s.store, LogID: s.log, Places: places,
		}}))
	case native.SessionCallVerbRead:
		event, isOurs := s.events[q.one.LogSeq]
		isCopy := slices.ContainsFunc(s.parcels, func(p *parcel) bool {
			return p.copy.LogSeq == q.one.LogSeq && q.one.Copy != nil && *q.one.Copy == native.SessionCopyPlace{MailboxID: s.store, Session: p.copy.Session, Seq: p.copy.Seq}
		})
		if !isOurs || !isCopy {
			event.Status = native.SessionReadOneStatusNotForYou
		}
		return must(native.EncodeSessionReadOneAnswer(native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: q.id, Result: &event}))
	case native.SessionCallVerbRefuse:
		for _, p := range s.parcels {
			p.refused = p.refused || p.copy.Seq == q.refuse.Seq
		}
		return must(native.EncodeSessionRefuseAnswer(native.SessionCallAnswer[native.SessionRefuseResult]{RequestID: q.id, Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}))
	}
	if q.beat.Presence == nil {
		delete(s.presence, q.beat.End)
		return must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: q.id, Presence: native.HeartbeatPresenceEnded}))
	}
	s.presence[q.beat.Presence.ClientInstanceID] = true
	if s.unknown != 0 {
		return tryAgain(s.unknown)(q)
	}
	mail := native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: s.store, LogID: s.log, ListRead: s.list != nil, Newest: map[string]uint64{s.session: s.seq},
		TakenOff: map[string][]string{}, Gaps: len(s.gaps) > 0, GivenAgain: s.again != nil, ReplacesWanted: s.names,
	}
	for session, b := range s.inherited {
		if !b.isOver() {
			mail.Newest[session] = b.newest()
		}
	}
	if s.list != nil {
		mail.ListSeq, mail.ListWrite, mail.TakenOff = &s.list.ListSeq, s.list.Write, s.list.TakenOff
	}
	return beatAnswer(q, mail)
}

func (s *readService) at(p native.SessionPlace) native.SessionPlace {
	if p.LogID == "" {
		p.LogID = s.log
	}
	return p
}

func (s *readService) states(r native.SessionListRequest, rights nativeclient.Rights) *native.SessionListResult {
	if r.End != "" {
		if s.list != nil && s.list.ListID == r.End {
			s.list = nil
		}
		return &native.SessionListResult{Status: native.SessionListStatusEnded}
	}
	isOwn := s.list != nil && r.Base != nil && *r.Base == s.list.SessionListBase
	switch {
	case s.list == nil && !(r.Whole && r.LastWrite == s.lastWrite):
		return &native.SessionListResult{Status: native.SessionListStatusNoList, LastWrite: s.lastWrite}
	case s.list != nil && !isOwn:
		l := *s.list
		return &native.SessionListResult{Status: native.SessionListStatusChanged, List: &l, ContextID: s.under}
	}
	next := native.SessionList{TakenOff: map[string][]string{}}
	if s.list != nil {
		next = *s.list
		next.TakenOff = maps.Clone(next.TakenOff)
	}
	next.Topics = slices.DeleteFunc(slices.Clone(next.Topics), func(t string) bool { return slices.Contains(r.Remove, t) })
	for reason, topics := range next.TakenOff {
		next.TakenOff[reason] = slices.DeleteFunc(slices.Clone(topics), func(t string) bool { return slices.Contains(r.Saved, t) })
		if len(next.TakenOff[reason]) == 0 {
			delete(next.TakenOff, reason)
		}
	}
	result := &native.SessionListResult{Status: native.SessionListStatusStored}
	for _, t := range r.Add {
		switch {
		case s.refused[t] != "":
			result.Refused = append(result.Refused, native.SessionTopicRefusal{Topic: t, Reason: s.refused[t], Instead: topicTwo})
		case s.later[t] != 0:
			if result.Later == nil {
				result.Later = &native.SessionTopicsLater{}
			}
			result.Later.Topics = append(result.Later.Topics, t)
			result.Later.RetryAfterMs = max(result.Later.RetryAfterMs, uint64(s.later[t].Milliseconds()))
		case !slices.Contains(next.Topics, t):
			next.Topics = append(next.Topics, t)
		}
	}
	s.lists++
	next.SessionListBase = native.SessionListBase{LogID: s.log, ListSeq: s.lists, Write: fmt.Sprintf("%032x", s.lists)}
	if r.Start {
		next.ListID = fmt.Sprint("sign-in-", s.lists)
		for _, t := range s.added {
			if !slices.Contains(next.Topics, t) {
				next.Topics = append(next.Topics, t)
			}
		}
		result.PathChangeSaved, result.Gap, result.Added = s.path, s.answerGap, s.added
		s.names, s.added = s.names && r.Replaces == nil && !r.NewSession, nil
	}
	if r.Replaces != nil {
		result.Replaced = map[string]native.SessionReplaced{}
		for _, session := range r.Replaces {
			word, isKnown := s.replaced[session]
			if !isKnown {
				word = native.SessionReplaced{Status: native.SessionReplacedStatusUnknown}
			}
			result.Replaced[session] = word
		}
	}
	s.list, s.under, s.lastWrite = &next, rights.Context, next.Write
	l := next
	result.List = &l
	return result
}

func (s *readService) page(r native.SessionMailRequest) *native.SessionMailPage {
	p := &native.SessionMailPage{MailboxID: s.store, LogID: s.log, Gaps: slices.Clone(s.gaps)}
	after, named := r.After[s.session]
	through := native.SessionPlace{Seq: after, LogID: s.log, LogSeq: 10 * after}
	if !named {
		through, p.HostHandled = s.at(s.place), s.handled
	}
	if !s.inheritedPage(r, p) {
		return p
	}
	newest := s.seq
	if s.behind > 0 {
		s.behind--
		newest = max(through.Seq, newest-1)
	}
	for _, m := range s.parcels {
		if m.copy.Seq <= through.Seq || m.copy.Seq > newest {
			continue
		}
		if len(p.Copies) == s.pageMost {
			p.More = true
			break
		}
		through = native.SessionPlace{Seq: m.copy.Seq, LogID: m.copy.LogID, LogSeq: m.copy.LogSeq}
		isHidden := m.hidden || s.hides && !slices.Contains(s.sees, m.copy.OriginProject) && m.copy.Kind != native.SessionMailCopyKindProjectRemoved
		if !isHidden && !m.refused {
			c := m.copy
			if c.Fault == "" {
				c.HandledElsewhere = "no"
			}
			p.Copies = append(p.Copies, c)
		}
	}
	if !p.More && r.Reach > newest {
		p.RetryAfterMs = 1000
	}
	p.Through[s.session] = through
	return p
}

func (s *readService) givesAgain(p *native.SessionMailPage) *native.SessionMailPage {
	if s.again == nil {
		return p
	}
	for _, m := range s.parcels {
		if m.copy.Seq >= s.again.next && m.copy.Seq <= s.again.to && len(p.GivenAgain) < native.SessionMailPageMaxGivenAgain {
			c := m.copy
			c.HandledElsewhere = "no"
			p.GivenAgain = append(p.GivenAgain, native.SessionGivenCopy{GivenAt: s.again.givenAt, SessionMailCopy: c})
		}
	}
	return p
}

func (s *readService) inheritedPage(r native.SessionMailRequest, p *native.SessionMailPage) (isThrough bool) {
	p.Through = map[string]native.SessionPlace{}
	for _, session := range slices.Sorted(maps.Keys(s.inherited)) {
		b := s.inherited[session]
		if b.isOver() {
			continue
		}
		through := s.at(b.place)
		if after, named := r.After[session]; named {
			through = native.SessionPlace{Seq: after, LogID: s.log, LogSeq: 10 * after}
		}
		for _, c := range b.parcels {
			if c.Seq > through.Seq && len(p.Copies) < s.pageMost {
				through = native.SessionPlace{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}
				p.Copies = append(p.Copies, c)
			}
		}
		p.Through[session] = through
		switch {
		case through.Seq < b.newest():
			p.More = true
			return false
		case b.isLate:
			p.RetryAfterMs = 1000
			return false
		}
	}
	return true
}

func (s *readService) inherits(session string, texts ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inherited == nil {
		s.inherited = map[string]*inheritedBox{}
	}
	b := s.inherited[session]
	if b == nil {
		b = &inheritedBox{}
		s.inherited[session] = b
	}
	for _, text := range texts {
		seq := b.newest() + 1
		c := s.writes(text, seq)
		c.Session, c.MessageID, c.HandledElsewhere = session, inheritedID(seq), "no"
		b.parcels = append(b.parcels, c)
	}
}

func inheritedID(seq uint64) string { return fmt.Sprintf("%064x", 0xdef000+seq) }

func messageID(seq uint64) string { return fmt.Sprintf("%064x", 0xabc000+seq) }

func (s *readService) writes(text string, seq uint64) native.SessionMailCopy {
	return native.SessionMailCopy{
		Session: s.session, Seq: seq, Before: s.seq, LogID: s.log, LogSeq: 10 * seq, ListSeq: s.lists, MessageID: messageID(seq),
		Kind: native.SessionMailCopyKindMessage, FirstAt: uint64(time.Now().UnixMilli()), PublicationDigest: copyName(seq), Publisher: "agent",
		MentionDedupeKeys: map[string]string{}, OriginSubject: "notifications.acme.one", OriginProject: "ACME", Body: body(text),
	}
}

func (s *readService) keeps(c native.SessionMailCopy) {
	s.seq = c.Seq
	s.parcels = append(s.parcels, &parcel{copy: c})
}

func (s *readService) stores(text string, with ...func(*native.SessionMailCopy)) uint64 {
	s.mu.Lock()
	c := s.writes(text, s.seq+1)
	for _, change := range with {
		change(&c)
	}
	s.keeps(c)
	conn, isDead := s.conn, s.liveDead
	s.mu.Unlock()
	if !isDead && conn != nil {
		header, raw := s.liveText(c, conn.rights)
		conn.brings(header, raw)
	}
	return c.Seq
}

func (s *readService) liveText(c native.SessionMailCopy, rights nativeclient.Rights) (nats.Header, []byte) {
	headers, raw, err := native.EncodeSessionLiveCopy(native.SessionLiveCopy{MailboxID: s.store, SessionMailCopy: c})
	if err != nil {
		panic(err)
	}
	header := nats.Header(headers.Map())
	header.Set(native.HeaderNatsStream, native.MailboxStream)
	header.Set(native.HeaderNatsSubject, native.SessionMailboxPrefix+s.session+"."+rights.Context)
	header.Set(native.HeaderNatsSequence, native.FormatSequence(c.Seq))
	header.Set(native.HeaderNatsLastSequence, "0")
	return header, raw
}

func (c *mailConnection) brings(header nats.Header, raw []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := time.Now().Add(lag)
	if !at.After(c.live) {
		at = c.live.Add(time.Nanosecond)
	}
	c.live = at
	time.AfterFunc(time.Until(at), func() {
		select {
		case <-c.over:
		default:
			c.events.Live(header, raw)
		}
	})
}

type serviceState struct {
	conn       *mailConnection
	list       *native.SessionList
	handled    *native.SessionHandled
	parcels    []*parcel
	requests   []mailRequest
	presence   map[string]bool
	seq, lists uint64
}

func (s *readService) state() serviceState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return serviceState{s.conn, s.list, s.handled, slices.Clone(s.parcels), slices.Clone(s.requests), maps.Clone(s.presence), s.seq, s.lists}
}

func (s *readService) with(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *readService) treats(treat func(q mailRequest, n int) *mailTreatment) {
	s.with(func() { s.treat = treat })
}

func (s *readService) sent(verb string) (all []mailRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.requests {
		if q.Verb == verb {
			all = append(all, q)
		}
	}
	return all
}

func (s *readService) last(verb string) mailRequest {
	s.t.Helper()
	all := s.sent(verb)
	if len(all) == 0 {
		s.t.Fatalf("no %s went out", verb)
	}
	return all[len(all)-1]
}

func (s *readService) nth(verb string, n int) mailRequest {
	s.t.Helper()
	all := s.sent(verb)
	if len(all) < n {
		s.t.Fatalf("%d calls of %s went out, want %d or more", len(all), verb, n)
	}
	return all[n-1]
}

func (s *readService) placeIs(seq uint64) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.place.Seq != seq || seq != 0 && s.place.LogSeq != 10*seq {
		s.t.Errorf("the service has the place %+v, want %d", s.place, seq)
	}
}

func (s *readService) follows(want ...string) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.list == nil && want != nil:
		s.t.Errorf("the service has no list, want %q", want)
	case s.list != nil && !slices.Equal(s.list.Topics, want):
		s.t.Errorf("the service has the topics %q, want %q", s.list.Topics, want)
	}
}

type mailItem struct {
	At     time.Time
	Item   nativeclient.Item
	Text   string
	answer func(nativeclient.Answer) uint64
}

type mailHost struct {
	*host
	mu      sync.Mutex
	disk    nativeclient.SessionMail
	follows []string
	lost    bool
	items   []*mailItem
	news    []nativeclient.SessionNews
	answers func(*mailItem) *nativeclient.Answer
	saves   func(n int) (after time.Duration, err error)
	keeps   func(n int, stored func(error)) bool
	names   func(n int) error
	asked   int
	renews  func()
	blocks  func()
	fails   func(*mailItem) error
	said    map[string]nativeclient.Answer
	record  map[string]nativeclient.Answer
}

func (h *mailHost) starts() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.record = maps.Clone(h.said)
}

func (h *mailHost) Tell(w nativeclient.Word) {
	h.host.Tell(w)
	if w.Kind == nativeclient.WordRightsWanted && h.renews != nil {
		h.renews()
	}
}

func (h *mailHost) Give(ctx context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	if item.Mail == nil {
		return h.host.Give(ctx, item, answer)
	}
	g := &mailItem{At: time.Now(), Item: item, answer: answer}
	switch m := item.Mail; {
	case m.Message != nil:
		if g.Text = m.Message.Envelope.PayloadSummary; m.Message.GivenAt != 0 {
			g.Text = fmt.Sprint(g.Text, " at ", m.Message.GivenAt)
		}
	case m.Unreadable != nil:
		g.Text = "unreadable " + m.Unreadable.MessageID
	default:
		g.Text = "gap " + m.Gap.Gap.GapID
	}
	h.mu.Lock()
	if known, has := h.record[g.Text]; has {
		h.mu.Unlock()
		g.answer(known)
		return nil
	}
	h.items = append(h.items, g)
	answers, fails := h.answers, h.fails
	h.mu.Unlock()
	if fails != nil {
		if err := fails(g); err != nil {
			return err
		}
	}
	if answers != nil {
		if a := answers(g); a != nil {
			if *a != nativeclient.NotNow {
				h.mu.Lock()
				h.said[g.Text] = *a
				h.mu.Unlock()
			}
			g.answer(*a)
		}
	}
	return nil
}

func (h *mailHost) Save(_ context.Context, news nativeclient.SessionNews, stored func(error)) {
	if h.blocks != nil {
		h.blocks()
	}
	h.mu.Lock()
	h.news = append(h.news, news)
	if h.keeps != nil && h.keeps(len(h.news), func(err error) {
		if err == nil {
			h.writes(news)
		}
		stored(err)
	}) {
		h.mu.Unlock()
		return
	}
	after, err := time.Duration(0), error(nil)
	if h.saves != nil {
		after, err = h.saves(len(h.news))
	}
	h.mu.Unlock()
	finish := func() {
		if err == nil {
			h.writes(news)
		}
		stored(err)
	}
	if after == 0 {
		finish()
		return
	}
	time.AfterFunc(after, finish)
}

func (h *mailHost) writes(news nativeclient.SessionNews) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ended := func(c nativeclient.TopicChange) bool {
		return slices.Contains(news.Answered, c.ID) || !c.Ends && c.WasFollowed && slices.ContainsFunc(news.TakenOff, func(n nativeclient.TopicNotice) bool {
			return n.Topic == c.Topic && n.Reason != "changed_elsewhere"
		})
	}
	h.disk.Changes = slices.DeleteFunc(slices.Concat(news.Changes, h.disk.Changes), ended)
	if news.List != nil {
		h.disk.List = news.List
	}
	if news.ListWasAsked {
		h.disk.ListWasAsked = true
	}
	if news.ListAskIsOver {
		h.disk.ListWasAsked = false
	}
	if news.PathChangeSaved != "" {
		h.disk.PathChangeSaved = news.PathChangeSaved
	}
	if news.ProjectRecord != "" {
		h.disk.ProjectRecord = news.ProjectRecord
	}
	h.disk.Replaced = slices.Clone(h.disk.Replaced)
	for _, said := range news.Replaced {
		at := slices.IndexFunc(h.disk.Replaced, func(r nativeclient.ReplacedSession) bool { return r.Session == said.Session })
		if at < 0 {
			h.disk.Replaced = append(h.disk.Replaced, said)
			continue
		}
		h.disk.Replaced[at] = said
	}
	if news.LeftOut != nil {
		h.disk.LeftOut = *news.LeftOut
	}
	for _, n := range news.TakenOff {
		h.follows = slices.DeleteFunc(h.follows, func(t string) bool { return t == n.Topic })
	}
	for _, n := range news.TakenOn {
		if !slices.Contains(h.follows, n.Topic) {
			h.follows = append(h.follows, n.Topic)
		}
		for i := range h.disk.Changes {
			c := &h.disk.Changes[i]
			c.WasFollowed = c.WasFollowed && (c.Topic != n.Topic || c.Ends)
		}
	}
	if news.FollowsGone {
		h.follows = nil
		if h.disk.List != nil {
			h.disk.List = &nativeclient.SavedList{At: h.disk.List.At}
		}
	}
	h.disk.IsNew = false
}

func (h *mailHost) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	h.mu.Lock()
	h.asked++
	var err error
	if h.names != nil {
		err = h.names(h.asked)
	}
	var all []nativeclient.TopicChange
	if err == nil && !h.lost {
		for _, topic := range h.follows {
			at := slices.IndexFunc(h.disk.Changes, func(c nativeclient.TopicChange) bool { return c.Topic == topic && !c.Ends })
			if at < 0 {
				h.disk.Changes = append(h.disk.Changes, nativeclient.TopicChange{ID: fmt.Sprint("whole-", h.asked, "-", topic), Topic: topic, WasFollowed: true})
				at = len(h.disk.Changes) - 1
			}
			all = append(all, h.disk.Changes[at])
		}
	}
	h.mu.Unlock()
	answer(all, !h.lost, err)
}

func (h *mailHost) texts() (all []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.items {
		all = append(all, g.Text)
	}
	return all
}

func (h *mailHost) got(want ...string) {
	h.t.Helper()
	if got := h.texts(); !slices.Equal(got, want) {
		h.t.Errorf("the host got %q, want %q", got, want)
	}
}

func (h *mailHost) nth(n int) *mailItem {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.items) < n {
		h.t.Fatalf("the host got %d items, want %d or more", len(h.items), n)
	}
	return h.items[n-1]
}

func (h *mailHost) answersWith(answers func(*mailItem) *nativeclient.Answer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answers = answers
}

func (h *mailHost) stored() (disk nativeclient.SessionMail, news []nativeclient.SessionNews) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.disk, slices.Clone(h.news)
}

func handlesMail(*mailItem) *nativeclient.Answer { return &nativeclient.Handled }

func (h *mailHost) hears(kinds ...nativeclient.WordKind) (all []told) {
	h.host.mu.Lock()
	defer h.host.mu.Unlock()
	for _, w := range h.words {
		if slices.Contains(kinds, w.Kind) {
			all = append(all, w)
		}
	}
	return all
}

type mailRig struct {
	*nativeclient.Session
	t      testing.TB
	svc    *readService
	host   *mailHost
	logs   *logs
	config nativeclient.Config
	starts int
	ids    int
	stands atomic.Int64
	mu     sync.Mutex
	crash  chan struct{}
}

func (r *mailRig) passes(d time.Duration) {
	r.t.Helper()
	for until := time.Now().Add(d); time.Now().Before(until); {
		select {
		case <-r.crash:
			r.Session.Close()
			r.start()
		case <-time.After(time.Until(until)):
		}
	}
	synctest.Wait()
}

func (r *mailRig) SetRights(rights nativeclient.Rights) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.config.Rights = rights
	r.Session.SetRights(rights)
}

func (r *mailRig) signsInAnew() {
	time.AfterFunc(time.Second, func() {
		r.mu.Lock()
		rights := r.config.Rights
		r.mu.Unlock()
		r.SetRights(rights)
	})
}

func newMailRig(t testing.TB, roles ...nativeclient.Role) *mailRig {
	r := &mailRig{
		t: t, svc: newReadService(t, newService(t)), logs: &logs{}, crash: make(chan struct{}, 1),
		host: &mailHost{host: &host{t: t, answers: handles}, answers: handlesMail, said: map[string]nativeclient.Answer{}},
	}
	r.host.disk.ListConfirmedAt = time.Now()
	r.config = nativeclient.Config{
		Session: mySession, Roles: roles, Host: r.host, Rights: rights("full"), Dial: r.svc.dial,
		Presence: func() native.Presence {
			return native.Presence{Plugin: "test", PluginVersion: "1", MachineID: "m", Host: "h", Dir: "/", Title: "t", Capabilities: []string{"steer"}}
		},
		Log: slog.New(slog.NewJSONHandler(r.logs, nil)),
	}
	r.config.Rights.Projects, r.config.Rights.NamesProjects = []string{"ACME"}, true
	r.host.renews = r.signsInAnew
	return r
}

func (r *mailRig) start() {
	r.t.Helper()
	r.starts++
	r.host.starts()
	r.config.ClientInstanceID = fmt.Sprint("process-", r.starts)
	mail, _ := r.host.stored()
	mail.Changes = slices.Clone(mail.Changes)
	r.config.Mail = &mail
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := nativeclient.Start(r.config)
	if err != nil {
		r.t.Fatal(err)
	}
	r.Session = s
	r.t.Cleanup(s.Close)
}

func (r *mailRig) hasList(topics ...string) {
	r.svc.with(func() {
		r.svc.lists++
		l := native.SessionList{
			SessionListBase: native.SessionListBase{LogID: r.svc.log, ListSeq: r.svc.lists, Write: fmt.Sprintf("%032x", r.svc.lists)},
			ListID:          fmt.Sprint("sign-in-", r.svc.lists), Topics: topics, TakenOff: map[string][]string{},
		}
		r.svc.list, r.svc.lastWrite, r.svc.under = &l, l.Write, r.config.Rights.Context
	})
	r.savesTheList()
}

func (r *mailRig) savesTheList() {
	l := r.svc.state().list
	r.host.disk.List = &nativeclient.SavedList{At: nativeclient.ListAt{LogID: l.LogID, ListSeq: l.ListSeq, Write: l.Write}, Topics: l.Topics}
	r.host.follows = slices.Clone(l.Topics)
}

func (r *mailRig) signedIn(topics ...string) {
	r.t.Helper()
	r.hasList(topics...)
	r.start()
	after(2 * time.Second)
	if n := len(r.svc.sent(native.SessionCallVerbMail)); n != 1 {
		r.t.Fatalf("%d reads went out at the start, want 1: %s", n, r.logs)
	}
}

func (r *mailRig) wishes(topic string, ends bool) string {
	c := r.wishesBeforeTheStart(topic, ends)
	r.Change(c)
	return c.ID
}

func (r *mailRig) wishesBeforeTheStart(topic string, ends bool) nativeclient.TopicChange {
	r.host.mu.Lock()
	r.ids++
	c := nativeclient.TopicChange{ID: fmt.Sprint("wish-", r.ids), Topic: topic, Ends: ends}
	if waits := slices.IndexFunc(r.host.disk.Changes, func(c nativeclient.TopicChange) bool { return c.Topic == topic }); waits >= 0 {
		c.WasFollowed = !ends && r.host.disk.Changes[waits].WasFollowed
	} else {
		c.WasFollowed = !ends && slices.Contains(r.host.follows, topic)
	}
	r.host.disk.Changes = append(r.host.disk.Changes, c)
	r.host.follows = slices.DeleteFunc(r.host.follows, func(t string) bool { return t == topic })
	if !ends {
		r.host.follows = append(r.host.follows, topic)
	}
	r.host.mu.Unlock()
	return c
}

func (r *mailRig) breaks() { r.svc.roles.lose(nil) }

func (r *mailRig) mailbox() nativeclient.MailboxStatus {
	r.t.Helper()
	s, known := r.MailStatus().Mailboxes[r.config.Session]
	if !known {
		r.t.Fatal("the session knows nothing of its own mailbox")
	}
	return s
}
