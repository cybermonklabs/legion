package driver

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	_ "unsafe"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestALeaveEndsASlowCome(t *testing.T) {
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 3, Out: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	came := make(chan error, 1)
	go func() { came <- d.Come(time.Hour) }()
	testwait.UntilPolling(t, time.Millisecond, "the first session to come", func() (State, bool) {
		state := d.State()
		return state, state.Here == 1
	})
	left := make(chan error, 1)
	go func() { left <- d.Leave() }()
	if err := testwait.Receive(t, "the leave to end", left); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the come to end", came); err == nil {
		t.Error("the come does not say that not all came")
	}
	if state := d.State(); state.Here != 0 {
		t.Fatalf("after the leave %d sessions are here", state.Here)
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordIsWholeOnceEndHasAnswered(t *testing.T) {
	out := t.TempDir()
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 3, Out: out, Word: "w"})
	if err != nil {
		t.Fatal(err)
	}
	isOver := false
	server := httptest.NewServer(d.Handler(func() { isOver = true }))
	if _, err := Tell(testwait.Context(t), strings.TrimPrefix(server.URL, "http://"), "w", AskEnd, Ask{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, MachineFile)); err != nil {
		t.Errorf("the record lacks its last file: %v", err)
	}
	if server.Close(); !isOver {
		t.Error("nobody hears that the driver has ended")
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordStandsForWholeWhereEachTableIs(t *testing.T) {
	unread := errors.New("no reading of the machine")
	for _, c := range []struct {
		name    string
		spoil   func(*Driver) error
		ends    error
		isWhole bool
	}{
		{"a table that was cut short", func(d *Driver) error { return d.record.messages.file.Close() }, os.ErrClosed, false},
		{"a machine that could not be read", func(d *Driver) error {
			d.machine = func() (fanouttest.MachineUse, error) { return fanouttest.MachineUse{}, unread }
			return nil
		}, unread, true},
	} {
		out := t.TempDir()
		d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 3, Out: out})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.spoil(d); err != nil {
			t.Fatal(err)
		}
		if err := d.End(); !errors.Is(err, c.ends) {
			t.Errorf("with %s the driver ends with %v, want %v", c.name, err, c.ends)
		}
		if _, err := os.Stat(filepath.Join(out, MachineFile)); (err == nil) != c.isWhole {
			t.Errorf("with %s: %v for the file that stands for whole tables, want it there: %v", c.name, err, c.isWhole)
		}
	}
}

func TestASessionThatEndsAndComesAgainInOneMomentIsHere(t *testing.T) {
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 20, Out: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Come(0); err != nil {
		t.Fatal(err)
	}
	for _, s := range d.sessions {
		s.changes = []change{{list: fanouttest.ReplayList{Kind: fanouttest.OwnEndKind}}, {list: fanouttest.ReplayList{Topics: []string{"notifications.ci.failure"}}}}
		s.listed(native.SessionListResult{List: &native.SessionList{}})
	}
	if err := d.Play(time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	testwait.UntilPolling(t, time.Millisecond, "each session to be here again after its end", func() (here int, all bool) {
		for _, s := range d.sessions {
			s.turn.Lock()
			if s.isHere() && len(s.day) == 1 {
				here++
			}
			s.turn.Unlock()
		}
		return here, here == len(d.sessions)
	})
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

type played struct {
	*Driver
	*session
	t   *testing.T
	out string
}

func returned(t *testing.T) *played {
	t.Helper()
	out := t.TempDir()
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 1, Out: out})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := errors.Join(d.Leave(), d.Come(0)); err != nil {
			t.Fatal(err)
		}
	}
	return &played{d, d.sessions[0], t, out}
}

func (p *played) reads(mailbox string, more uint64, seqs ...uint64) {
	p.t.Helper()
	page := native.SessionMailPage{MailboxID: mailbox, RetryAfterMs: more}
	for _, seq := range seqs {
		page.Copies = append(page.Copies, native.SessionMailCopy{Session: p.name, Seq: seq, LogSeq: seq, MessageID: fmt.Sprint(mailbox, seq)})
	}
	p.paged(page, time.Now())
	for _, c := range page.Copies {
		item := nativeclient.Item{Mail: &nativeclient.SessionItem{Message: &nativeclient.SessionMessage{Mail: c}}}
		if err := p.Give(p.t.Context(), item, func(nativeclient.Answer) uint64 { return 0 }); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *played) confirms(mailbox string, seq uint64) {
	p.receipted(native.SessionPlaces{MailboxID: mailbox, Places: map[string]native.SessionPlace{p.name: {Seq: seq}}}, nil, time.Now())
}

func (p *played) rows(name string) (all []map[string]string) {
	p.t.Helper()
	if err := p.End(); err != nil {
		p.t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(p.out, name))
	if err != nil {
		p.t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	names := strings.Split(lines[0], "\t")
	for _, line := range lines[1:] {
		row := map[string]string{}
		for i, value := range strings.Split(line, "\t") {
			row[names[i]] = value
		}
		all = append(all, row)
	}
	return all
}

func TestAReceiptClosesTheMessagesOfItsOwnMailboxAlone(t *testing.T) {
	p := returned(t)
	p.reads("a", 0, 1, 500)
	p.confirms("a", 1)
	p.reads("b", 0, 1, 2, 3)
	p.confirms("b", 1)
	if open := p.State().Returning; open != 1 {
		t.Errorf("%d sessions are returning, and one waits for the receipts of 2 and 3", open)
	}
	p.confirms("b", 2)
	p.confirms("a", 500)
	if len(p.open) != 1 || p.open[0].id != "b3" {
		t.Errorf("the messages without a receipt are %v, want b3 alone", p.open)
	}
	p.confirms("b", 3)
	if open := p.State().Returning; open != 0 {
		t.Errorf("%d sessions are returning, and all mail of the new mailbox has its receipt", open)
	}
}

func TestAReturnHasAllItsMailWhenTheLastMessageThatWaitedComes(t *testing.T) {
	for with, run := range map[string]struct {
		plays func(*played)
		last  string
	}{
		"an empty last page": {func(p *played) {
			p.reads("a", 1000, 7)
			p.confirms("a", 7)
			if open := p.State().Returning; open != 1 {
				p.t.Errorf("%d sessions are returning, and the service has named more mail for one", open)
			}
			p.reads("a", 0)
		}, "a7"},
		"a mailbox made anew": {func(p *played) {
			p.reads("a", 0, 7)
			p.reads("b", 0, 3)
			p.confirms("b", 3)
		}, "b3"},
	} {
		t.Run(with, func(t *testing.T) {
			p := returned(t)
			run.plays(p)
			if open := p.State().Returning; open != 0 {
				t.Errorf("%d sessions are returning, and all mail has its receipt", open)
			}
			got := map[string]string{}
			for _, row := range p.rows(MessagesFile) {
				got[row["message_id"]] = row["got_ns"]
			}
			if rows := p.rows(ReturnsFile); len(rows) != 1 || got[run.last] == "" || rows[0]["all_ns"] != got[run.last] || rows[0]["receipt_ns"] == "" {
				t.Errorf("the returns are %v, want one that has all its mail when %s came, at %s, and its receipt", rows, run.last, got[run.last])
			}
		})
	}
}

func TestAReturnWaitsForTheMailThatIsGivenAgain(t *testing.T) {
	p := returned(t)
	const all = native.SessionMailPageMaxGivenAgain + 1
	for from := uint64(1); from <= all; from += native.SessionMailPageMaxGivenAgain {
		page := native.SessionMailPage{MailboxID: "a"}
		for seq := from; seq <= min(all, from+native.SessionMailPageMaxGivenAgain-1); seq++ {
			page.GivenAgain = append(page.GivenAgain, native.SessionGivenCopy{GivenAt: 5, SessionMailCopy: native.SessionMailCopy{Session: p.name, Seq: seq, LogSeq: seq, MessageID: fmt.Sprint("again", seq)}})
		}
		p.paged(page, time.Now())
		var given []native.SessionGivenID
		for _, c := range page.GivenAgain {
			item := nativeclient.Item{Mail: &nativeclient.SessionItem{Message: &nativeclient.SessionMessage{Mail: c.SessionMailCopy, GivenAt: c.GivenAt}}}
			if err := p.Give(t.Context(), item, func(nativeclient.Answer) uint64 { return 0 }); err != nil {
				t.Fatal(err)
			}
			given = append(given, native.SessionGivenID{GivenAt: c.GivenAt, Session: p.name, Seq: c.Seq})
		}
		if open := p.State().Returning; open != 1 {
			t.Errorf("%d sessions are returning, and mail from number %d on that is given again has no receipt yet", open, from)
		}
		p.receipted(native.SessionPlaces{MailboxID: "a"}, given, time.Now())
	}
	if open := p.State().Returning; open != 0 {
		t.Errorf("%d sessions are returning, and all mail has its receipt", open)
	}
	if rows := p.rows(ReturnsFile); len(rows) != 1 || rows[0]["all_ns"] == "" || rows[0]["receipt_ns"] == "" {
		t.Errorf("the returns are %v, want one with its mail and its receipt", rows)
	}
}

func TestASessionOwesItsEndUntilTheReadServiceHasEndedItsList(t *testing.T) {
	p := returned(t)
	isOwed := func() bool {
		p.session.turn.Lock()
		defer p.session.turn.Unlock()
		return p.owesEnd
	}
	p.follow([]string{"a"})
	if err := errors.Join(p.Leave(), p.takes(fanouttest.ReplayList{Kind: fanouttest.OwnEndKind})); err != nil {
		t.Fatal(err)
	}
	isGone := func() {
		t.Helper()
		testwait.UntilPolling(t, time.Millisecond, "the session to go", func() (State, bool) { return p.State(), p.State().Here == 0 })
	}
	isTold := func(times int) {
		t.Helper()
		p.State()
		said, err := os.ReadFile(filepath.Join(p.out, WordsFile))
		if err != nil {
			t.Fatal(err)
		}
		if told := strings.Count(string(said), "\tnot ended\t"); told != times {
			t.Errorf("the record says %d times that an end did not get through, want %d", told, times)
		}
	}
	if err := errors.Join(p.Come(0), p.Leave()); err != nil || !isOwed() {
		t.Fatalf("the session left before it had its list, and owes its end: %t (%v)", isOwed(), err)
	}
	isTold(1)
	if err := p.Come(0); err != nil {
		t.Fatal(err)
	}
	ask, err := native.EncodeSessionListRequest(native.SessionListRequest{RequestID: strings.Repeat("a", 32), End: strings.Repeat("b", 32)})
	if err != nil {
		t.Fatal(err)
	}
	p.asksForList(ask, time.Unix(0, 7))
	p.listed(native.SessionListResult{List: &native.SessionList{}})
	if isGone(); !isOwed() {
		t.Error("the read service has not answered the end, and the session owes none")
	}
	isTold(2)
	if err := p.Come(0); err != nil {
		t.Fatal(err)
	}
	p.asksForList(ask, time.Unix(0, 8))
	p.listed(native.SessionListResult{List: &native.SessionList{}, Status: native.SessionListStatusEnded})
	if isGone(); isOwed() || len(p.follows) != 0 {
		t.Errorf("the read service has ended the list, and the session owes its end: %t, and follows %q", isOwed(), p.follows)
	}
	isTold(2)
	ended := slices.DeleteFunc(p.rows(WordsFile), func(row map[string]string) bool { return row["word"] != "ended" })
	if len(ended) != 1 || ended[0]["about"] != "asked_ns=7" {
		t.Errorf("the record says of the end %v, want that it came once and was first asked for at 7", ended)
	}
}

func TestATopicStaysWhereAFollowOfItWaits(t *testing.T) {
	for with, news := range map[string]nativeclient.SessionNews{
		"taken off": {TakenOff: []nativeclient.TopicNotice{{Topic: "a", Reason: "no_right"}}},
		"refused":   {Refused: []nativeclient.TopicRefusal{{Topic: "a", Reason: "no_right"}}},
	} {
		t.Run(with, func(t *testing.T) {
			p := returned(t)
			p.follow([]string{"a"})
			p.Save(t.Context(), news, func(error) {})
			p.WholeList(t.Context(), func(all []nativeclient.TopicChange, isKnown bool, err error) {
				if len(all) != 1 || all[0].Topic != "a" || !isKnown || err != nil {
					t.Errorf("the session names %v, %t (%v), and its follow of a waits", all, isKnown, err)
				}
				if p.mu.TryLock() {
					p.mu.Unlock()
					t.Error("a change of the day can come before the whole list")
				}
			})
			if err := p.End(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestACommandAfterTheEndIsRefused(t *testing.T) {
	p := returned(t)
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{AskCome: p.Come(0), AskPlay: p.Play(time.Now()), AskSend: p.Send(t.Context(), 1)} {
		if !errors.Is(err, errOver) {
			t.Errorf("%s after the end says %v", name, err)
		}
	}
	if here := p.State().Here; here != 0 {
		t.Errorf("%d sessions came after the end", here)
	}
}

type silentLog struct{ jetstream.JetStream }

func (silentLog) PublishAsync(string, []byte, ...jetstream.PublishOpt) (jetstream.PubAckFuture, error) {
	return noAnswer{}, nil
}

type noAnswer struct{ jetstream.PubAckFuture }

func (noAnswer) Ok() <-chan *jetstream.PubAck { return nil }

func (noAnswer) Err() <-chan error { return nil }

func TestASendEndsWhereTheLogDoesNotAnswer(t *testing.T) {
	p := returned(t)
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		if err := p.sends(t.Context(), silentLog{}, p.sessions); err == nil || time.Since(began) != sentWithin {
			t.Errorf("the send ended after %s with %v, want an error after %s", time.Since(began), err, sentWithin)
		}
	})
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordNamesTheTopicsThatWaitAndThoseThatWaitNoLonger(t *testing.T) {
	p := returned(t)
	p.Tell(nativeclient.Word{Kind: nativeclient.WordTopicsWait, Topics: []string{"notifications.team.a", "notifications.team.b"}})
	p.Tell(nativeclient.Word{Kind: nativeclient.WordTopicsAnswered, Topics: []string{"notifications.team.b"}})
	words := map[string]string{}
	for _, row := range p.rows(WordsFile) {
		words[row["word"]] = row["about"]
	}
	want := map[string]string{"topics_wait": "notifications.team.a notifications.team.b", "topics_answered": "notifications.team.b"}
	if words["topics_wait"] != want["topics_wait"] || words["topics_answered"] != want["topics_answered"] {
		t.Errorf("the words are %v, want %v among them", words, want)
	}
}

func TestTheRecordSaysWhichGapCameWhichWayAndEachNumberOfAMessage(t *testing.T) {
	p := returned(t)
	gap := nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "the-gap", Kind: "lost", Since: 1_798_000_000_123, LastLost: 7}}
	copied := native.SessionMailCopy{MessageID: "the-message", LogSeq: 40, Seq: 8}
	for _, item := range []nativeclient.SessionItem{{Gap: &gap}, {Message: &nativeclient.SessionMessage{Mail: copied}}} {
		if err := p.Give(t.Context(), nativeclient.Item{Mail: &item}, func(nativeclient.Answer) uint64 { return 0 }); err != nil {
			t.Fatal(err)
		}
	}
	p.Save(t.Context(), nativeclient.SessionNews{Gap: &gap}, func(error) {})
	words := map[string]string{}
	for _, row := range p.rows(WordsFile) {
		if strings.HasPrefix(row["word"], "gap") {
			words[row["word"]] = row["about"]
		}
	}
	const about = "the-gap kind=lost since=1798000000123 last_lost=7"
	if want := map[string]string{"gap in the mail": about, "gap with the list": about}; !maps.Equal(words, want) {
		t.Errorf("the words are %v, want %v", words, want)
	}
	messages := p.rows(MessagesFile)
	if len(messages) != 1 || messages[0]["log_seq"] != "40" || messages[0]["mailbox_seq"] != "8" || messages[0]["message_id"] != "the-message" {
		t.Errorf("the messages are %v, want one with the numbers 40 in the log and 8 in the mailbox", messages)
	}
}

func TestTheJudgeFindsItsColumnsInTheRecord(t *testing.T) {
	p := returned(t)
	p.reads("a", 0, 1)
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
	if _, err := fanouttest.ReadHosts([]string{p.out}); err != nil {
		t.Errorf("the judge reads the driver's record: %v", err)
	}
}

func TestEachSessionShowsTheAuthServiceAnAddressOfItsOwn(t *testing.T) {
	var mu sync.Mutex
	asked := map[string]string{}
	auth := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var body struct{ Session string }
		err := json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		if asked[r.Header.Get("X-Forwarded-For")] = body.Session; err != nil {
			t.Error(err)
		}
	}))
	defer auth.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("a-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := New(Config{
		Servers: []string{"nats://127.0.0.1:1"}, Sessions: 3, Out: t.TempDir(),
		Login: &Login{Auth: auth.URL, Pod: token, Registrar: token, ProxyHeader: "X-Forwarded-For"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(d.Register(t.Context()), d.End()); err != nil {
		t.Fatal(err)
	}
	delete(asked, "")
	if len(asked) != 3 {
		t.Errorf("the auth service sees the addresses %v, want one for each of 3 sessions", asked)
	}
}

func signsInAt(t *testing.T, auth http.HandlerFunc, registrar bool, sessions int) *played {
	t.Helper()
	server := httptest.NewServer(auth)
	t.Cleanup(server.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("a-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	login := &Login{Auth: server.URL, Pod: token}
	if registrar {
		login.Registrar = token
	}
	out := t.TempDir()
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: sessions, Out: out, Login: login})
	if err != nil {
		t.Fatal(err)
	}
	return &played{d, d.sessions[0], t, out}
}

func refuses(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }

func TestALeaveAndAnEndCutOffASignInOfThePlay(t *testing.T) {
	for with, goes := range map[string]func(*Driver) error{"leave": (*Driver).Leave, "end": (*Driver).End} {
		t.Run(with, func(t *testing.T) {
			p := signsInAt(t, refuses, false, 1)
			p.isListed = false
			p.changes = []change{{list: fanouttest.ReplayList{Topics: []string{"a"}}}}
			if err := errors.Join(p.Come(0), p.Play(time.Now())); err != nil {
				t.Fatal(err)
			}
			testwait.UntilPolling(t, time.Millisecond, "the session to sign in", func() (State, bool) { return p.State(), p.State().Here == 1 })
			gone := make(chan error, 1)
			go func() { gone <- goes(p.Driver) }()
			if err := testwait.Receive(t, "the answer to "+with, gone); err != nil {
				t.Error(err)
			}
			if err := p.End(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestASignInThatWaitsIsPartOfTheReturn(t *testing.T) {
	p := signsInAt(t, refuses, false, 1)
	p.wasHere, p.slow = true, func() <-chan time.Time { return time.After(time.Millisecond) }
	began := time.Now()
	came := make(chan error, 1)
	go func() { came <- p.Come(0) }()
	testwait.UntilPolling(t, time.Millisecond, "a word of the sign-in that waits", func() (string, bool) {
		state := p.State()
		said, err := os.ReadFile(filepath.Join(p.out, WordsFile))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%+v %s", state, said), state.Here == 1 && state.Returning == 1 && strings.Contains(string(said), "no login yet\t")
	})
	waited := time.Now()
	if err := p.Leave(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the come to end", came); err == nil {
		t.Error("the come does not say that not all came")
	}
	if state := p.State(); state.Here != 0 || state.Returning != 0 {
		t.Errorf("after the leave the driver stands at %+v", state)
	}
	rows := p.rows(ReturnsFile)
	if len(rows) != 1 || rows[0]["all_ns"] != "" || rows[0]["asked_ns"] < fmt.Sprint(began.UnixNano()) || rows[0]["asked_ns"] > fmt.Sprint(waited.UnixNano()) {
		t.Errorf("the returns are %v, want one from before its sign-in waited, without its mail", rows)
	}
}

func TestASignInThatWaitsForRightsSaysWhatItLacks(t *testing.T) {
	p := signsInAt(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"a","token_type":"DPoP","expires_in":3600,"envoy_path_problem":"no such path"}`))
	}, false, 1)
	slow := make(chan time.Time, 1)
	p.slow = func() <-chan time.Time { return slow }
	came := make(chan error, 1)
	go func() { came <- p.Come(0) }()
	reasonOf := func(word string) (reason string) {
		testwait.UntilPolling(t, time.Millisecond, "the word "+word, func() (string, bool) {
			p.State()
			said, err := os.ReadFile(filepath.Join(p.out, WordsFile))
			if err != nil {
				t.Fatal(err)
			}
			_, after, isSaid := strings.Cut(string(said), "\t"+word+"\t")
			reason, _, _ = strings.Cut(after, "\n")
			return string(said), isSaid
		})
		return reason
	}
	lacks := reasonOf("no rights")
	slow <- time.Now()
	if waits := reasonOf("no login yet"); waits != lacks || !strings.Contains(lacks, "no such path") {
		t.Errorf("the sign-in says %q while it waits, and lacks its rights because of %q", waits, lacks)
	}
	if err := p.Leave(); err != nil {
		t.Error(err)
	}
	if err := testwait.Receive(t, "the come to end", came); err == nil {
		t.Error("the come does not say that not all came")
	}
}

func TestNoSessionIsRegisteredThroughAProxyForThisMachine(t *testing.T) {
	p := signsInAt(t, refuses, true, 1)
	p.cfg.Login.Auth = strings.Replace(p.cfg.Login.Auth, "127.0.0.1", "LOCALHOST", 1)
	if err := p.Register(t.Context()); !errors.Is(err, cipheraddr.ErrProxiedLocalhost) {
		t.Errorf("the registration at %s ends with %v, want %v", p.cfg.Login.Auth, err, cipheraddr.ErrProxiedLocalhost)
	}
}

type plainServer struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
	said  chan []string
}

func startPlain(t *testing.T) *plainServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &plainServer{Listener: listener, said: make(chan []string, 1000)}
	t.Cleanup(p.stop)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.conns = append(p.conns, conn)
			p.mu.Unlock()
			go p.serve(conn)
		}
	}()
	return p
}

func (p *plainServer) serve(conn net.Conn) {
	_, _ = conn.Write([]byte(`INFO {"server_id":"plain","version":"2.15.4","proto":1,"headers":true,"max_payload":1048576}` + "\r\n"))
	var said []string
	for lines := bufio.NewScanner(conn); lines.Scan(); said = append(said, lines.Text()) {
		if lines.Text() == "PING" {
			_, _ = conn.Write([]byte("PONG\r\n"))
		}
	}
	_ = conn.Close()
	p.said <- said
}

func (p *plainServer) stop() {
	_ = p.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.conns {
		_ = conn.Close()
	}
}

func (p *plainServer) came() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.conns)
}

func TestTheSessionsOfADeadServerComeToBothOthers(t *testing.T) {
	plain := []*plainServer{startPlain(t), startPlain(t), startPlain(t)}
	cfg := Config{Sessions: 300, Out: t.TempDir()}
	for _, p := range plain {
		cfg.Servers = append(cfg.Servers, p.Addr().String())
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	lost := make(chan *session, 2*cfg.Sessions)
	dial := func(s *session) {
		t.Helper()
		conn, err := s.dial(t.Context(), nativeclient.Rights{Context: strings.Repeat("0", 64)}, nativeclient.Events{
			Push: func([]byte) {}, Live: func(nats.Header, []byte) {}, Lost: func(error) { lost <- s }, Failed: func(error) {},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
	}
	for _, s := range d.sessions {
		dial(s)
	}
	var before []int
	for _, p := range plain {
		before = append(before, p.came())
	}
	plain[0].stop()
	for range before[0] {
		dial(testwait.Receive(t, "a session of the dead server to lose its connection", lost))
	}
	for i, p := range plain[1:] {
		if came := p.came() - before[i+1]; came < before[0]/10 {
			t.Errorf("of the %d sessions of the dead server %d came to server %d, want a tenth of them or more at each of the two others", before[0], came, i+1)
		}
	}
	if err := d.End(); err != nil {
		t.Error(err)
	}
}

func TestAServerWithoutTLSHearsNothingWhereAnotherIsAskedForIt(t *testing.T) {
	plain := startPlain(t)
	d, err := New(Config{Servers: []string{plain.Addr().String(), " tls://127.0.0.1:1"}, Sessions: 1, Out: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := d.sessions[0].dial(t.Context(), nativeclient.Rights{Context: strings.Repeat("0", 64)}, nativeclient.Events{Push: func([]byte) {}, Lost: func(error) {}, Failed: func(error) {}})
	if err == nil {
		conn.Close()
		t.Error("the session is connected, and the one server that is there offers no TLS")
	}
	if said := testwait.Receive(t, "the session to leave the server without TLS", plain.said); len(said) != 0 {
		t.Errorf("the session told the server without TLS %q, want no word", said)
	}
	if err := d.End(); err != nil {
		t.Error(err)
	}
}

func TestTheDayEndsATopicThatTheReadServiceGaveBack(t *testing.T) {
	back := nativeclient.SessionNews{List: &nativeclient.SavedList{Topics: []string{"a", "b"}}}
	for name, run := range map[string]struct {
		day  []string
		news nativeclient.SessionNews
		next []string
		want []string
	}{
		"given back":                   {nil, back, []string{"b", "c"}, []string{"ends a", "follows c"}},
		"given back after a new list":  {[]string{"b", "c"}, back, nil, []string{"follows b", "follows c", "ends a"}},
		"gone":                         {nil, nativeclient.SessionNews{FollowsGone: true}, []string{"b", "c"}, []string{"follows b", "follows c"}},
		"gone after a new list":        {[]string{"b", "c"}, nativeclient.SessionNews{FollowsGone: true}, nil, []string{"follows b", "follows c"}},
		"gone, and the same list next": {[]string{"b", "c"}, nativeclient.SessionNews{FollowsGone: true}, []string{"b", "c"}, []string{"follows b", "follows c"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := returned(t)
			p.follow([]string{"a", "b"})
			if err := errors.Join(p.Leave(), p.Forget()); err != nil {
				t.Fatal(err)
			}
			if run.day != nil {
				p.follow(run.day)
			}
			p.Save(t.Context(), run.news, func(error) {})
			if run.next != nil {
				p.follow(run.next)
			}
			var wishes []string
			for _, c := range p.mail.Changes {
				wishes = append(wishes, map[bool]string{true: "ends ", false: "follows "}[c.Ends]+c.Topic)
			}
			if !slices.Equal(wishes, run.want) {
				t.Errorf("the session asks for %q, want %q", wishes, run.want)
			}
			if follows := slices.Sorted(slices.Values(p.follows)); !slices.Equal(follows, []string{"b", "c"}) {
				t.Errorf("the session follows %q, and the day says b and c", follows)
			}
			if err := p.End(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestASendWithoutALoginIsRefused(t *testing.T) {
	p := signsInAt(t, refuses, false, 1)
	if err := p.Send(t.Context(), 1); err == nil || !strings.Contains(err.Error(), "-log-token") {
		t.Errorf("the send says %v, want what to do about its missing login", err)
	}
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
}

func TestEachServerOfAListIsNamedOrTheListIsRefused(t *testing.T) {
	for _, c := range []struct {
		servers, logServers, want, wantLog []string
		refused                            string
	}{
		{servers: []string{"n1:4222", " n2:4222", ""}, want: []string{"nats://n1:4222", "nats://n2:4222"}, wantLog: []string{"nats://n1:4222", "nats://n2:4222"}},
		{servers: []string{"n1:4222"}, logServers: []string{" n3:4222"}, want: []string{"nats://n1:4222"}, wantLog: []string{"nats://n3:4222"}},
		{servers: []string{"", " "}, refused: "no server"},
		{servers: []string{"n1:4222", "ws://n2:80"}, refused: "entry 2 of the servers"},
		{servers: []string{"n1:4222"}, logServers: []string{"n3:4222", "ws://n4:80"}, refused: "entry 2 of the log's servers"},
	} {
		d, err := New(Config{Servers: c.servers, LogServers: c.logServers, Sessions: 1, Out: t.TempDir()})
		if c.refused != "" {
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%q and %q give %v, want a refusal with %q", c.servers, c.logServers, err, c.refused)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(d.cfg.Servers, c.want) || !slices.Equal(d.cfg.LogServers, c.wantLog) {
			t.Errorf("%q and %q become %q and %q, want %q and %q", c.servers, c.logServers, d.cfg.Servers, d.cfg.LogServers, c.want, c.wantLog)
		}
		if err := d.End(); err != nil {
			t.Error(err)
		}
	}
}

//go:linkname builtFrom github.com/sjawhar/envoy/internal/buildversion.commit
var builtFrom string

func TestTheRecordSaysWhichCommitTheDriverCarries(t *testing.T) {
	defer func() { builtFrom = "" }()
	commit := strings.Repeat("a", 40)
	for of, want := range map[string]string{"": "this driver carries no commit\n", commit: "this driver is built from legion@" + commit + "\n"} {
		builtFrom = of
		out := t.TempDir()
		d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 1, Out: out})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(out, BuildFile)); err != nil || string(got) != want {
			t.Errorf("with the commit %q the record says %q (%v), want %q", of, got, err, want)
		}
		if err := d.End(); err != nil {
			t.Error(err)
		}
	}
}

func TestTheRegistrationStopsAtItsFirstFailure(t *testing.T) {
	const sessions = 10 * registersAtOnce
	var asked, elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	for with, answer := range map[string]http.HandlerFunc{
		"a refusal": refuses,
		"a redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		},
	} {
		t.Run(with, func(t *testing.T) {
			asked.Store(0)
			p := signsInAt(t, func(w http.ResponseWriter, r *http.Request) { asked.Add(1); answer(w, r) }, true, sessions)
			if err := p.Register(t.Context()); err == nil || !strings.Contains(err.Error(), "register driver-") {
				t.Errorf("the registration says %v, want the session that failed", err)
			}
			if n := asked.Load(); n > 2*registersAtOnce {
				t.Errorf("the auth service was asked %d times for %d sessions, want no more than those under way at the first failure", n, sessions)
			}
			if err := p.End(); err != nil {
				t.Fatal(err)
			}
		})
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("another server got the tokens %d times", n)
	}
}
