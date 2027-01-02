package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestAReturnEndsWithItsLastReceiptAlsoWhereThePageAfterItIsEmpty(t *testing.T) {
	p := returned(t)
	p.reads("a", 1000, 7)
	p.confirms("a", 7)
	if open := p.State().Returning; open != 1 {
		t.Errorf("%d sessions are returning, and the service has named more mail for one", open)
	}
	p.reads("a", 0)
	if open := p.State().Returning; open != 0 {
		t.Errorf("%d sessions are returning, and all mail has its receipt", open)
	}
	rows := p.rows(ReturnsFile)
	if len(rows) != 1 || rows[0]["all_ns"] == "" || rows[0]["receipt_ns"] == "" || rows[0]["all_ns"] > rows[0]["receipt_ns"] {
		t.Errorf("the returns are %v, want one that has all its mail no later than its receipt", rows)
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
