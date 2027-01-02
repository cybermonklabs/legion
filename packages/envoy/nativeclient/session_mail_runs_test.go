package nativeclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmailruns"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

type mailRunsClient struct {
	out     *sessionmailruns.Outside
	session *nativeclient.Session
	id      string
	record  *mailRunsRecord

	mu     sync.Mutex
	rights string
	stands int
	turn   chan struct{}
	conns  map[int]*mailRunsConnection
	list   *nativeclient.SavedList
	waits  []nativeclient.TopicChange
	beside mailRunsBeside
}

type mailRunsBeside struct {
	Projects string
	CameBy   uint64
	TakenOff map[string]string
	Untold   []string
}

func (l *mailRunsRecord) starts(out *sessionmailruns.Outside, env sessionmailruns.Env) sessionmailruns.Client {
	saved := env.Saved
	l.isAnotherProgram(env.Session)
	c := &mailRunsClient{
		out: out, id: env.Session, record: l, rights: env.Rights, turn: make(chan struct{}), conns: map[int]*mailRunsConnection{}, waits: mailRunsChanges(saved.Changes),
	}
	if saved.ProjectRecord != "" {
		if err := json.Unmarshal([]byte(saved.ProjectRecord), &c.beside); err != nil {
			panic(err)
		}
	}
	if l := saved.List; l != nil {
		c.list = &nativeclient.SavedList{
			At:     nativeclient.ListAt{LogID: l.At.LogID, ListSeq: l.At.ListSeq, Write: l.At.Write, CameBy: c.beside.CameBy},
			Topics: l.Topics, LeavesOut: l.LeavesOut, TakenOff: c.beside.TakenOff, Untold: c.beside.Untold,
		}
	}
	session, err := nativeclient.Start(nativeclient.Config{
		Session: env.Session, ClientInstanceID: env.Process, Host: c, Rights: c.rightsCalled(env.Rights), Dial: c.dial,
		Presence: func() native.Presence { return env.Presence },
		Times:    dialsAtOnceAndWaitsForTheRun,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Mail: &nativeclient.SessionMail{
			Changes: mailRunsChanges(saved.Changes), List: c.list, ListConfirmedAt: saved.ListConfirmedAt, PathChangeSaved: saved.PathChangeSaved,
			ListWasAsked: saved.ListWasAsked, ProjectRecord: c.beside.Projects, IsNew: saved.IsNew,
		},
	})
	if err != nil {
		panic(err)
	}
	if !*everyCall {
		session.FixesTheMailsPauses()
	}
	c.session = session
	return c
}

var dialsAtOnceAndWaitsForTheRun = nativeclient.Times{Lasting: time.Nanosecond}

func mailRunsChanges(changes []sessionmailruns.Change) []nativeclient.TopicChange {
	all := make([]nativeclient.TopicChange, len(changes))
	for i, change := range changes {
		all[i] = nativeclient.TopicChange(change)
	}
	return all
}

func (c *mailRunsClient) rightsCalled(name string) nativeclient.Rights {
	seen := c.out.Authority(name)
	return nativeclient.Rights{Context: c.out.ContextID(name), Authority: name, Projects: seen.Projects(), NamesProjects: seen.Scope() == native.RoleScopeNamed}
}

type mailRunsConnection struct {
	c      *mailRunsClient
	number int
	events nativeclient.Events
	once   sync.Once
	over   chan struct{}
}

func (c *mailRunsClient) dial(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	for {
		c.mu.Lock()
		number, turn := c.stands, c.turn
		if c.rights != rights.Authority {
			c.mu.Unlock()
			return nil, errors.New("the session has other rights by now")
		}
		if number != 0 {
			conn := &mailRunsConnection{c: c, number: number, events: events, over: make(chan struct{})}
			c.conns[number] = conn
			c.mu.Unlock()
			return conn, nil
		}
		c.mu.Unlock()
		select {
		case <-turn:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (c *mailRunsClient) turns(rights string, stands int) (before *mailRunsConnection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	before = c.conns[c.stands]
	c.rights, c.stands = rights, stands
	close(c.turn)
	c.turn = make(chan struct{})
	return before
}

func (c *mailRunsClient) present() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rights
}

func (c *mailRunsClient) Up(conn int) { c.turns(c.present(), conn) }

func (c *mailRunsClient) Down(int) {
	if conn := c.turns(c.present(), 0); conn != nil {
		conn.events.Lost(errors.New("the connection broke"))
	}
}

func (c *mailRunsClient) Rights(rights string) {
	c.turns(rights, 0)
	c.session.SetRights(c.rightsCalled(rights))
}

func (c *mailRunsClient) Live(conn int, headers map[string][]string, body []byte) {
	c.mu.Lock()
	on := c.conns[conn]
	c.mu.Unlock()
	if on != nil {
		c.record.isLive(nats.Header(headers))
		on.events.Live(nats.Header(headers), body)
	}
}

func (n *mailRunsConnection) Close() { n.once.Do(func() { close(n.over) }) }

func (n *mailRunsConnection) Send(subject string, header nats.Header, body []byte, _ string) (nativeclient.Pending, error) {
	parts := strings.Split(subject, ".")
	verb, under := parts[3], parts[len(parts)-1]
	if stated := header.Get(native.RoleAuthorityHeader); verb != native.HeartbeatVerb && n.c.out.ContextID(stated) != under {
		under = "a header that does not match its subject"
	}
	hears := func([]byte) {}
	switch verb {
	case native.SessionCallVerbList:
		body = n.c.record.listGoesOut(body, n.c.followsThatWait())
	case native.SessionCallVerbRefuse:
		hears = n.c.record.refusalGoesOut(n.number, body)
	case native.SessionCallVerbMail:
		hears = n.c.record.readGoesOut(n.number, body)
	}
	p := &mailRunsPending{over: n.over, answer: make(chan []byte, 1)}
	n.c.out.Call(n.number, verb, under, body, func(raw []byte) {
		hears(raw)
		select {
		case p.answer <- raw:
		default:
		}
	})
	return p, nil
}

type mailRunsPending struct {
	over   <-chan struct{}
	answer chan []byte
}

func (p *mailRunsPending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case raw := <-p.answer:
		return raw, nil
	case <-p.over:
	case <-ctx.Done():
	}
	return nil, nativeclient.ErrNoAnswer
}

func (c *mailRunsClient) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	var given sessionmailruns.Item
	switch mail := item.Mail; {
	case mail.Message != nil:
		given.Mail = &mail.Message.Mail
	case mail.Unreadable != nil:
		given.Unreadable = &sessionmailruns.Unreadable{MessageID: mail.Unreadable.MessageID, Newer: mail.Unreadable.NewerFormat, Format: mail.Unreadable.Format}
	default:
		given.Gap = &sessionmailruns.Gap{SessionMailPageGap: mail.Gap.Gap, FollowsSlept: mail.Gap.FollowsSlept}
	}
	taken := c.out.Give(given, int(item.PutOffs), func(a sessionmailruns.Answer) int {
		switch a {
		case sessionmailruns.NotNow:
			return int(answer(nativeclient.NotNow))
		case sessionmailruns.Never:
			return int(answer(nativeclient.Never))
		}
		return int(answer(nativeclient.Handled))
	})
	if !taken {
		return errors.New("the host is not there")
	}
	return nil
}

func (c *mailRunsClient) Save(_ context.Context, news nativeclient.SessionNews, stored func(error)) {
	if news.Gap != nil {
		panic("the service of the runs puts no gap into an answer to a list")
	}
	c.mu.Lock()
	list, beside := c.list, c.beside
	c.mu.Unlock()
	saves := sessionmailruns.News{
		Answered: news.Answered, FollowsGone: news.FollowsGone, ListWasAsked: news.ListWasAsked, ListAskIsOver: news.ListAskIsOver, PathChangeSaved: news.PathChangeSaved,
		TakenOff: mailRunsWords(news.TakenOff), TakenOn: mailRunsWords(news.TakenOn),
	}
	for _, change := range news.Changes {
		saves.Changes = append(saves.Changes, sessionmailruns.Change(change))
	}
	for _, no := range news.Refused {
		saves.Refused = append(saves.Refused, sessionmailruns.TopicWord(no))
	}
	for _, m := range news.Missing {
		isOfTheProject := func(project string) bool { return project == m.Project }
		switch isStillGone := m.Until.IsZero() && !m.Since.IsZero(); {
		case isStillGone:
			c.record.gone = append(c.record.gone, m.Project)
		case slices.ContainsFunc(c.record.gone, isOfTheProject):
			c.record.gone = slices.DeleteFunc(c.record.gone, isOfTheProject)
		default:
			saves.Missing = append(saves.Missing, sessionmailruns.Missing(m))
		}
	}
	if l := news.List; l != nil {
		if !isTheSavedListWithout(news.TakenOff, l, list) {
			saves.List = &sessionmailruns.List{At: native.SessionListBase{LogID: l.At.LogID, ListSeq: l.At.ListSeq, Write: l.At.Write}, Topics: l.Topics, LeavesOut: l.LeavesOut}
		}
		list = l
	}
	if news.FollowsGone && list != nil {
		list = &nativeclient.SavedList{At: list.At}
	}
	if list != nil {
		beside.CameBy, beside.TakenOff, beside.Untold = list.At.CameBy, list.TakenOff, list.Untold
	}
	if news.ProjectRecord != "" {
		beside.Projects = news.ProjectRecord
	}
	text, err := json.Marshal(beside)
	if err != nil {
		panic(err)
	}
	saves.ProjectRecord = string(text)
	c.out.Save(saves, func(err error) {
		if err == nil {
			c.mu.Lock()
			c.list, c.beside = list, beside
			c.saves(news)
			c.mu.Unlock()
		}
		stored(err)
	})
}

func (c *mailRunsClient) saves(news nativeclient.SessionNews) {
	c.waits = slices.DeleteFunc(slices.Clone(c.waits), func(change nativeclient.TopicChange) bool {
		return slices.Contains(news.Answered, change.ID) || !change.Ends && change.WasFollowed && slices.ContainsFunc(news.TakenOff, func(n nativeclient.TopicNotice) bool {
			return n.Topic == change.Topic && n.Reason != "changed_elsewhere"
		})
	})
	isNew := func(change nativeclient.TopicChange) bool {
		return !slices.ContainsFunc(c.waits, func(known nativeclient.TopicChange) bool { return known.ID == change.ID })
	}
	for _, change := range slices.Backward(news.Changes) {
		if isNew(change) {
			c.waits = slices.Insert(c.waits, 0, change)
		}
	}
}

func (c *mailRunsClient) followsThatWait() (topics []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	last := map[string]nativeclient.TopicChange{}
	for _, change := range c.waits {
		last[change.Topic] = change
	}
	for topic, change := range last {
		if !change.Ends {
			topics = append(topics, topic)
		}
	}
	return topics
}

func isTheSavedListWithout(off []nativeclient.TopicNotice, l, saved *nativeclient.SavedList) bool {
	if saved == nil || saved.At != l.At || len(off) == 0 {
		return false
	}
	isOff := func(topic string) bool {
		return slices.ContainsFunc(off, func(n nativeclient.TopicNotice) bool { return n.Topic == topic })
	}
	topics, leaves := slices.DeleteFunc(slices.Clone(saved.Topics), isOff), maps.Clone(saved.LeavesOut)
	maps.DeleteFunc(leaves, func(topic string, _ []string) bool { return isOff(topic) })
	return slices.Equal(topics, l.Topics) && maps.EqualFunc(leaves, l.LeavesOut, slices.Equal)
}

func mailRunsWords(notices []nativeclient.TopicNotice) (words []sessionmailruns.TopicWord) {
	for _, n := range notices {
		words = append(words, sessionmailruns.TopicWord{Topic: n.Topic, Reason: n.Reason})
	}
	return words
}

func (c *mailRunsClient) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	c.out.WholeList(func(changes []sessionmailruns.Change, known bool) {
		all := mailRunsChanges(changes)
		c.mu.Lock()
		c.saves(nativeclient.SessionNews{Changes: all})
		c.mu.Unlock()
		answer(all, known, nil)
	})
}

func (c *mailRunsClient) Tell(w nativeclient.Word) {
	told := sessionmailruns.Told{Since: w.Since, Topics: w.Topics, MessageID: w.MessageID}
	switch w.Kind {
	case nativeclient.WordLastHandled:
		told.Kind = sessionmailruns.ToldLastHandled
	case nativeclient.WordMailStill:
		if c.record.swallowsTheStandstill {
			return
		}
		told.Kind = sessionmailruns.ToldMailSilent
	case nativeclient.WordMailMoves:
		told.Kind = sessionmailruns.ToldMailAnswers
	case nativeclient.WordTopicsWait:
		told.Kind = sessionmailruns.ToldChangesSilent
	case nativeclient.WordTopicsAnswered:
		told.Kind = sessionmailruns.ToldChangesAnswered
	case nativeclient.WordCallRefused:
		told.Kind, told.Call = sessionmailruns.ToldCallUnfit, w.Reason
	case nativeclient.WordRightsWanted:
		c.session.SetRights(c.rightsCalled(c.present()))
		return
	case nativeclient.WordHeartbeatRefused:
		told.Kind, told.Call = sessionmailruns.ToldCallUnfit, native.HeartbeatVerb
	case nativeclient.WordStill, nativeclient.WordMoves, nativeclient.WordProjectGone:
		return
	default:
		panic(fmt.Sprintf("the runs cannot bring about the word %q", w.Kind))
	}
	c.out.Tell(told)
}

func (c *mailRunsClient) Change(changes ...sessionmailruns.Change) {
	all := mailRunsChanges(changes)
	c.mu.Lock()
	c.waits = append(slices.Clone(c.waits), all...)
	c.mu.Unlock()
	c.session.Change(all...)
}

func (c *mailRunsClient) Status() sessionmailruns.Status {
	all := c.session.MailStatus()
	own := all.Mailboxes[c.id]
	reads := map[string]uint64{}
	for why, n := range own.Reads {
		reads[string(why)] = n
	}
	return sessionmailruns.Status{
		ListConfirmedAt: all.ListConfirmedAt, NothingMissingAt: all.NothingMissingAt[c.id], DroppedLive: all.DroppedLive,
		Mail: sessionmailruns.MailStatus{
			Number: own.Number, Reach: own.Reach, Answered: own.Answered, AnsweredMovedAt: own.AnsweredMovedAt, OldestOpenSince: own.OldestOpenSince,
			HandledAbove: uint64(own.HandledAbove), CameLive: own.CameLive, CameByPage: own.CameByPage, Reads: reads,
		},
	}
}

func (c *mailRunsClient) Stop(within time.Duration) { hearsTheEnd(within, c.session.Stop) }

func (c *mailRunsClient) End(within time.Duration) {
	hearsTheEnd(within, func(ctx context.Context) { _ = c.session.End(ctx) })
}

func hearsTheEnd(within time.Duration, end func(context.Context)) {
	go func() {
		ctx := context.Background()
		if within > 0 {
			bounded, cancel := context.WithTimeout(ctx, within)
			defer cancel()
			ctx = bounded
		}
		end(ctx)
	}()
	synctest.Wait()
}

func (c *mailRunsClient) Crash() { go c.session.Close() }

type mailRunsRecord struct {
	alsoNames             string
	swallowsTheStandstill bool
	gone                  []string

	mu       sync.Mutex
	session  string
	wholes   []mailRunsWholeList
	names    map[mailRunsNumber]string
	refusals map[mailRunsNumber]*mailRunsRefusal
}

type mailRunsNumber struct {
	mailbox string
	seq     uint64
}

type mailRunsRefusal struct {
	message      string
	conn         int
	sent, overAt time.Time
}

func (l *mailRunsRecord) isAnotherProgram(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.session, l.names, l.refusals = session, map[mailRunsNumber]string{}, map[mailRunsNumber]*mailRunsRefusal{}
}

func (l *mailRunsRecord) isLive(header nats.Header) {
	seq, err := strconv.ParseUint(header.Get(native.HeaderNatsSequence), 10, 64)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names[mailRunsNumber{header.Get(native.HeaderMailboxID), seq}] = header.Get(native.HeaderMessageID)
}

func (l *mailRunsRecord) refusalGoesOut(conn int, body []byte) (hears func([]byte)) {
	r, err := native.DecodeSessionRefuseRequest(body)
	if err != nil {
		panic(err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	at := mailRunsNumber{r.MailboxID, r.Seq}
	l.refusals[at] = &mailRunsRefusal{message: l.names[at], conn: conn, sent: time.Now()}
	return func(raw []byte) {
		if a, err := native.DecodeSessionRefuseAnswer(raw); err == nil && a.Result != nil {
			l.mu.Lock()
			defer l.mu.Unlock()
			delete(l.refusals, at)
		}
	}
}

func (l *mailRunsRecord) readGoesOut(conn int, body []byte) (hears func([]byte)) {
	r, err := native.DecodeSessionMailRequest(body)
	if err != nil {
		panic(err)
	}
	return func(raw []byte) {
		a, err := native.DecodeSessionMailAnswer(raw)
		if err != nil || a.Result == nil {
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		through, after := a.Result.Through[l.session].Seq, r.After[l.session]
		for at, x := range l.refusals {
			isShown := slices.ContainsFunc(a.Result.Copies, func(c native.SessionMailCopy) bool { return c.MessageID == x.message })
			if x.overAt.IsZero() && x.message != "" && !isShown && at.mailbox == a.Result.MailboxID && conn > x.conn && after < at.seq && at.seq <= through {
				x.overAt = time.Now()
			}
		}
		for _, c := range a.Result.Copies {
			l.names[mailRunsNumber{a.Result.MailboxID, c.Seq}] = c.MessageID
		}
	}
}

var noWordOfARefusal = regexp.MustCompile(`^standstill: the host does not hear that the mail stands still: refuse ([0-9]+) has no answer$`)

func (l *mailRunsRecord) saysWhyNoWordComes(says string) bool {
	m := noWordOfARefusal.FindStringSubmatch(says)
	if m == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for at, x := range l.refusals {
		if strconv.FormatUint(at.seq, 10) == m[1] && !x.overAt.IsZero() && x.overAt.Sub(x.sent) < nativeclient.DefaultTimes().Still {
			return true
		}
	}
	return false
}

type mailRunsWholeList struct {
	base         uint64
	names, waits []string
}

func (l *mailRunsRecord) listGoesOut(body []byte, waits []string) []byte {
	r, err := native.DecodeSessionListRequest(body)
	if err != nil {
		panic(err)
	}
	if !r.Whole {
		return body
	}
	if l.alsoNames != "" {
		r.Add = append(r.Add, l.alsoNames)
		body = must(native.EncodeSessionListRequest(r))
	}
	list := mailRunsWholeList{names: r.Add, waits: waits}
	if r.Base != nil {
		list.base = r.Base.ListSeq
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.wholes = append(l.wholes, list)
	return body
}

var tooManyInTheWholeList = regexp.MustCompile(`^whole list: list on ([0-9]+) .* has \[(.*)\], and the list of its base has \[(.*)\]$`)

func (l *mailRunsRecord) saysWhichFollowsWait(says string, short func(string) string) bool {
	m := tooManyInTheWholeList.FindStringSubmatch(says)
	if m == nil {
		return false
	}
	has, base := strings.Fields(m[2]), strings.Fields(m[3])
	isIn := func(topics []string) func(string) bool {
		return func(topic string) bool { return slices.Contains(topics, topic) }
	}
	more := slices.DeleteFunc(slices.Clone(has), isIn(base))
	if len(more) != len(has)-len(base) {
		return false
	}
	shorts := func(topics []string) []string {
		all := make([]string, len(topics))
		for i, topic := range topics {
			all[i] = short(topic)
		}
		return all
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.wholes, func(list mailRunsWholeList) bool {
		return strconv.FormatUint(list.base, 10) == m[1] && slices.Equal(shorts(list.names), has) && len(slices.DeleteFunc(slices.Clone(more), isIn(shorts(list.waits)))) == 0
	})
}

const (
	mailFaultShare = 97
	mailTriesMost  = 20
)

func TestEveryMailRunHoldsOnTheLibraryEvenScripts(t *testing.T) {
	t.Parallel()
	playEverySecondMailScript(t, 0)
}

func TestEveryMailRunHoldsOnTheLibraryOddScripts(t *testing.T) {
	t.Parallel()
	playEverySecondMailScript(t, 1)
}

func TestAWholeListWithATopicThatNobodyFollowsStaysRed(t *testing.T) {
	t.Parallel()
	runs := readMailRuns(t)
	at := slices.IndexFunc(runs.Scripts, func(s sessionmailruns.Script) bool { return s.Name == "the list is lost a second time" })
	for name, also := range map[string]string{"the whole list of the library": "", "one topic more": runs.World.Topics["T4"].Topic} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := playMailRun(t, &runs, sessionmailruns.Run{Script: runs.Scripts[at]}, &mailRunsRecord{alsoNames: also}, new(mailJudgeDiffers))
			if isRed := slices.ContainsFunc(out.Broken, func(what string) bool { return strings.HasPrefix(what, "whole list: ") }); isRed != (also != "") {
				t.Errorf("the whole list is red %t: %q\n%s", isRed, out.Broken, strings.Join(out.Log, "\n"))
			}
		})
	}
}

const scriptOfAnEndedRefusal = "a refusal finds the copy gone"

func TestOnlyARefusalThatIsOverNeedsNoWord(t *testing.T) {
	t.Parallel()
	runs := readMailRuns(t)
	ended := slices.IndexFunc(runs.Scripts, func(s sessionmailruns.Script) bool { return s.Name == scriptOfAnEndedRefusal })
	silent := sessionmailruns.Script{Name: "no refusal is answered", Steps: []sessionmailruns.Step{
		{At: 0, Do: "start"}, {At: 2, Do: "store", Kinds: []string{"never"}}, {At: 2.2, Do: "away", For: 300},
	}}
	for name, c := range map[string]struct {
		script           sessionmailruns.Script
		swallows, hasRed bool
	}{
		"the refusal is over, and no word comes": {runs.Scripts[ended], true, false},
		"the refusal has no answer, and a word":  {silent, false, false},
		"the refusal has no answer, and no word": {silent, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := playMailRun(t, &runs, sessionmailruns.Run{Script: c.script}, &mailRunsRecord{swallowsTheStandstill: c.swallows}, new(mailJudgeDiffers))
			if isRed := slices.ContainsFunc(out.Broken, noWordOfARefusal.MatchString); isRed != c.hasRed {
				t.Errorf("the missing word is red %t, want %t: %q\n%s", isRed, c.hasRed, out.Broken, strings.Join(out.Log, "\n"))
			}
		})
	}
}

func readMailRuns(t *testing.T) sessionmailruns.Runs {
	t.Helper()
	raw, err := os.ReadFile("../../contracts/fixtures/envoy-native/session-mail-runs.json")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := sessionmailruns.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	runs.Form = sessionmailruns.Form{HearsLate: true, WaitsForThePage: true, DropsForASignIn: true}
	return runs
}

func playMailRun(t *testing.T, runs *sessionmailruns.Runs, run sessionmailruns.Run, record *mailRunsRecord, differs *mailJudgeDiffers) sessionmailruns.Outcome {
	short := func(topic string) string {
		for word, known := range runs.World.Topics {
			if known.Topic == topic {
				return word
			}
		}
		return topic
	}
	times := nativeclient.DefaultTimes()
	out := sessionmailruns.Play(t, runs, run, times.End+times.Farewell, record.starts)
	all := len(out.Broken)
	out.Broken = slices.DeleteFunc(slices.Clone(out.Broken), func(what string) bool { return record.saysWhichFollowsWait(what, short) })
	if len(out.Broken) < all {
		differs.wholes.Add(1)
	}
	all = len(out.Broken)
	out.Broken = slices.DeleteFunc(out.Broken, record.saysWhyNoWordComes)
	if len(out.Broken) < all {
		differs.ended.Add(1)
	}
	return out
}

func playEverySecondMailScript(t *testing.T, first int) {
	t.Helper()
	runs := readMailRuns(t)
	var mine []sessionmailruns.Script
	for i := first; i < len(runs.Scripts); i += 2 {
		mine = append(mine, runs.Scripts[i])
	}
	runs.Scripts = mine
	share, faults := uint32(mailFaultShare), fmt.Sprintf("one in %d of its faults", mailFaultShare)
	if *everyCall {
		share, faults = 1, "each of its faults"
	}
	differs := new(mailJudgeDiffers)
	search := nativeclient.NewSearch(t, "each of %d scripts, every second one, as it stands and with %s at each call, save, item and live copy, %v", len(mine), faults, differs)
	play := func(run sessionmailruns.Run) sessionmailruns.Outcome {
		search.Plays.Add(1)
		return playMailRun(t, &runs, run, new(mailRunsRecord), differs)
	}
	planned, begun := 0, new(atomic.Int64)
	holds := func(t *testing.T, run sessionmailruns.Run, out sessionmailruns.Outcome) {
		begun.Add(1)
		known, isKnown := mailDifferences[run.String()]
		isTheJudges := func(what string) bool {
			return slices.ContainsFunc(known.says, func(says string) bool { return strings.HasPrefix(what, says) })
		}
		for range mailTriesMost {
			red := slices.DeleteFunc(slices.Clone(out.Broken), isTheJudges)
			for _, what := range red {
				search.Complains(t, 1, what, run.String()+"\n"+strings.Join(out.Log, "\n"))
			}
			switch {
			case len(red) > 0:
				return
			case len(out.Broken) > 0:
				differs.plays.Add(1)
				t.Skipf("the judge says %q, and the library is right: %s", out.Broken, known.rule)
			case !out.Missed && (!isKnown || known.isRandom):
				return
			}
			out = play(run)
		}
		if isKnown {
			t.Fatalf("in %d plays the judge has said none of %q, so this entry of mailDifferences has to go", mailTriesMost, known.says)
		}
		t.Skipf("the call that the fault is for did not go out in %d plays", mailTriesMost)
	}
	t.Cleanup(func() {
		if int(begun.Load()) < planned {
			return
		}
		if differs.wholes.Load() == 0 {
			t.Error("in none of these runs the judge has objected to a follow that waits in a whole list, so saysWhichFollowsWait has to go")
		}
		if differs.ended.Load() == 0 && slices.ContainsFunc(mine, func(s sessionmailruns.Script) bool { return s.Name == scriptOfAnEndedRefusal }) {
			t.Error("in none of these runs the judge has wanted a word on a refusal that is over, so saysWhyNoWordComes has to go")
		}
	})
	single := runs.Single(func(s sessionmailruns.Script) sessionmailruns.Outcome {
		run := sessionmailruns.Run{Script: s}
		planned++
		ends := search.Part()
		defer ends()
		out := play(run)
		t.Run(run.String(), func(t *testing.T) { holds(t, run, out) })
		return out
	})
	for _, run := range single {
		if crc32.ChecksumIEEE([]byte(run.String()))%share != 0 {
			continue
		}
		planned++
		t.Run(run.String(), func(t *testing.T) {
			t.Parallel()
			ends := search.Part()
			defer ends()
			holds(t, run, play(run))
		})
	}
}

type mailDifference struct {
	says     []string
	rule     string
	isRandom bool
}

var readsForTheNumberOfARefusal = mailDifference{
	says: []string{"read: mail from the place reach 42 goes out without a reason"},
	rule: "a message comes live under the last number of one whose refusal has no answer, so a read goes before a receipt may pass that number",
}

var mailDifferences = map[string]mailDifference{
	"two servers differ, and a new connection comes/mail 12, answer_malformed": {
		says: []string{"gap: no receipt confirms gap 00000000000000000000000000000001", "handled: no receipt names m2"},
		rule: "a read that the service calls malformed goes again with the next regular heartbeat, and the receipt waits for its page",
	},
	"two servers differ, and a refusal names the mailbox/mail 7, answer_malformed": {
		says: []string{"gap: no receipt confirms gap 00000000000000000000000000000001"},
		rule: "a read that the service calls malformed goes again with the next regular heartbeat, and the receipt waits for its page",
	},
	"two servers differ, and a refusal names the mailbox/receipt 4, connection_breaks": {
		says: []string{"gap: no receipt confirms gap 00000000000000000000000000000001"},
		rule: "after other_mailbox a receipt for the same mailbox goes again only with growing pauses, also over a new connection",
	},
	"two servers differ, and a refusal names the mailbox/receipt 6, answer_late": {
		says: []string{"read: mail after 41 reach 0"},
		rule: "an other_mailbox to a call from before the present mailbox was taken in owes one read",
	},
	"a page never comes as far as a live copy that was dropped/mail 1, answer_malformed": {
		says: []string{"standstill: the host does not hear that the mail stands still: m2 is known", "standstill: the host hears that the mail stands still since 1m30.1"},
		rule: "the two minutes of a standstill begin once a page is wanted, and the page that brought a message began them anew",
	},
	"a refused message has the number of another one/as it stands":                      readsForTheNumberOfARefusal,
	"a refused message has the number of another one/heartbeat 1, answer_lost":          readsForTheNumberOfARefusal,
	"a refused message has the number of another one/heartbeat 3, crash_before_answer":  readsForTheNumberOfARefusal,
	"a refused message has the number of another one/heartbeat 4, mail_part_unreadable": readsForTheNumberOfARefusal,
	"a refused message has the number of another one/mail 3, other_mailbox_unasked":     readsForTheNumberOfARefusal,
	"a refused message has the number of another one/receipt 5, answer_unreadable":      readsForTheNumberOfARefusal,
	"nothing is left to send after changed/heartbeat 1, answer_unavailable_short": {
		says:     []string{"told: the library says that its list was confirmed at 2.", "told: the library says that nothing was missing at 2."},
		rule:     "a heartbeat that names the list which the host has saved confirms it, also where another list was refused while it was out; the judge objects only now and then, so this entry cannot ask to go",
		isRandom: true,
	},
}

type mailJudgeDiffers struct{ plays, wholes, ended atomic.Int64 }

func (d *mailJudgeDiffers) String() string {
	return fmt.Sprintf("%d of them with nothing but a known difference of the judge, %d with a follow that waits in a whole list, and %d with a refusal that is over", d.plays.Load(), d.wholes.Load(), d.ended.Load())
}
