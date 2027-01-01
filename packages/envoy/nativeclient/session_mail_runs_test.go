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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/sessionmailruns"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type mailRunsClient struct {
	out     *sessionmailruns.Outside
	session *nativeclient.Session
	id      string

	mu     sync.Mutex
	rights string
	stands int
	turn   chan struct{}
	conns  map[int]*mailRunsConnection
	list   *nativeclient.SavedList
	beside mailRunsBeside
}

type mailRunsBeside struct {
	Projects string
	CameBy   uint64
	TakenOff map[string]string
	Untold   []string
}

func startMailRunsClient(out *sessionmailruns.Outside, env sessionmailruns.Env) sessionmailruns.Client {
	c := &mailRunsClient{out: out, id: env.Session, rights: env.Rights, turn: make(chan struct{}), conns: map[int]*mailRunsConnection{}}
	saved := env.Saved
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
	return nativeclient.Rights{Context: c.out.ContextID(name), Authority: name, Projects: c.out.Authority(name).Projects()}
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
	p := &mailRunsPending{over: n.over, answer: make(chan []byte, 1)}
	n.c.out.Call(n.number, verb, under, body, func(raw []byte) {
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
		saves.Missing = append(saves.Missing, sessionmailruns.Missing(m))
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
			c.mu.Unlock()
		}
		stored(err)
	})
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
	c.out.WholeList(func(changes []sessionmailruns.Change, known bool) { answer(mailRunsChanges(changes), known, nil) })
}

func (c *mailRunsClient) Tell(w nativeclient.Word) {
	told := sessionmailruns.Told{Since: w.Since, Topics: w.Topics, MessageID: w.MessageID}
	switch w.Kind {
	case nativeclient.WordLastHandled:
		told.Kind = sessionmailruns.ToldLastHandled
	case nativeclient.WordMailStill:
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
	case nativeclient.WordStill, nativeclient.WordMoves:
		return
	default:
		panic(fmt.Sprintf("the runs cannot bring about the word %q", w.Kind))
	}
	c.out.Tell(told)
}

func (c *mailRunsClient) Change(changes ...sessionmailruns.Change) {
	c.session.Change(mailRunsChanges(changes)...)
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

func playEverySecondMailScript(t *testing.T, first int) {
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
	times := nativeclient.DefaultTimes()
	play := func(run sessionmailruns.Run) sessionmailruns.Outcome {
		search.Plays.Add(1)
		return sessionmailruns.Play(t, &runs, run, times.End+times.Farewell, startMailRunsClient)
	}
	holds := func(t *testing.T, run sessionmailruns.Run, out sessionmailruns.Outcome) {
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
	single := runs.Single(func(s sessionmailruns.Script) sessionmailruns.Outcome {
		run := sessionmailruns.Run{Script: s}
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
	"nothing is left to send after changed/heartbeat 1, answer_unavailable_short": {
		says:     []string{"told: the library says that its list was confirmed at 2.", "told: the library says that nothing was missing at 2."},
		rule:     "a heartbeat that names the list which the host has saved confirms it, also where another list was refused while it was out; the judge objects only now and then, so this entry cannot ask to go",
		isRandom: true,
	},
}

type mailJudgeDiffers struct{ plays atomic.Int64 }

func (d *mailJudgeDiffers) String() string {
	return fmt.Sprintf("%d of them with nothing but a known difference of the judge", d.plays.Load())
}
