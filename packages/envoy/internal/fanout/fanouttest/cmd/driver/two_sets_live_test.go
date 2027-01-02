//go:build natslive

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/driver"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	awaySetting = "DRIVER_TEST_SERVERS_AWAY_SECONDS"
	// nativeFile is the configuration that the hub component renders for the servers of the mail.
	nativeFile = "../../../../../infra/core/testdata/authorization-native.golden"
	// mostWaiting is how many messages the writer writes at most while a set is away: a session may have 256 waiting
	// before the read service needs its setting for old mail.
	mostWaiting = 2000
	noYesWithin = 5 * time.Second
)

// twoSets is every program on two sets of three servers each: the log stands on the first, with today's accounts, and
// the mail and its stores on the second, with the accounts of the native layout. Each program runs as it is built, and
// signs in at the auth service.
type twoSets struct {
	*servers
	log, mail *serverSet
	programs  map[string]*cmdtest.Process
	// health is where each program says whether it is ready.
	health map[string]string
	d      *drivers
	w         *writer
	here      []string
	away      time.Duration
	// stood counts the copies of each message in the mailboxes below the number next.
	stood map[mail]int
	next  uint64
	// waitsForAll makes each break, and the end, wait until every session has its mail, and has the sessions leave
	// before they are judged. The read service tells a session whose question met a store without a leader to ask
	// again after 5 to 30 seconds, and a session that leaves waits up to 15 seconds for its last answers. So that
	// takes longer than the programs need to go on.
	waitsForAll bool
}

type serverSet struct {
	*testnats.Cluster
	t       *testing.T
	streams map[string]nats.JetStreamContext
}

func nativeConfig(t *testing.T, keys testnats.CalloutKeys, makers map[string]string) string {
	t.Helper()
	rendered, err := os.ReadFile(nativeFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(rendered)
	change := func(pattern, by string) {
		t.Helper()
		found := regexp.MustCompile(pattern).FindAllStringIndex(text, -1)
		if len(found) != 1 {
			t.Fatalf("%s holds %q %d times, want once", nativeFile, pattern, len(found))
		}
		text = text[:found[0][0]] + by + text[found[0][1]:]
	}
	users := []string{keys.ServicePublic}
	for account, user := range makers {
		change(`(?m)^  `+account+` \{$`, fmt.Sprintf("  %s {\n    users: [ { nkey: %q } ]", account, user))
		users = append(users, user)
	}
	change(`"nkey": "U[A-Z2-7]{55}"`, fmt.Sprintf(`"nkey": %q`, keys.ServicePublic))
	change(`auth_users: \["U[A-Z2-7]{55}"\]`, fmt.Sprintf(`auth_users: ["%s"]`, strings.Join(users, `", "`)))
	change(`issuer: "A[A-Z2-7]{55}"`, fmt.Sprintf("issuer: %q", keys.IssuerPublic))
	change(`xkey: "X[A-Z2-7]{55}"`, fmt.Sprintf("xkey: %q", keys.XKeyPublic))
	return text
}

// startTwoSets starts everything. The long course, which waits for every session, writes more than a memory filesystem
// has room for, so its servers keep their stores on the disk. There a start alone can take half of the time that a
// short test has, since each vote of a server waits for the disk.
func startTwoSets(t *testing.T, waitsForAll bool) *twoSets {
	t.Helper()
	keys, start := testnats.NewCalloutKeys(t), testnats.StartClusterConfigWithSeed
	if waitsForAll {
		start = testnats.StartClusterOnDiskWithSeed
	}
	s, log := startServersFor(t, start, keys, "$JS.>", "$KV.>")

	layout, err := natslayout.Declared(natslayout.StepNative, natslayout.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	seeds, makers := map[string]string{}, map[string]string{}
	for _, account := range []string{natslayout.MailboxesAccount, natslayout.StoreAccount} {
		seeds[account], makers[account] = testnats.User(t)
	}
	second := start(t, 3, nativeConfig(t, keys, makers), seeds[natslayout.MailboxesAccount])
	s.native = map[string]*nats.Conn{}
	for _, account := range layout.Accounts {
		if seeds[account.Name] == "" {
			continue
		}
		conn, err := testnats.ConnectSeed(t, second.URL(), seeds[account.Name], comesBack)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		for _, stream := range account.JetStream.Streams {
			s.native[stream] = conn
		}
	}
	s.makesStores(64 << 20)

	a := &twoSets{
		servers: s, programs: map[string]*cmdtest.Process{}, health: map[string]string{}, stood: map[mail]int{}, next: 1, waitsForAll: waitsForAll, away: time.Duration(setting(t, awaySetting, 3)) * time.Second,
		log: &serverSet{log, t, map[string]nats.JetStreamContext{}}, mail: &serverSet{second, t, map[string]nats.JetStreamContext{}},
	}
	for stream := range s.js.StreamNames() {
		a.log.streams[stream] = s.js
	}
	for _, conn := range s.native {
		js := s.streams(conn)
		for stream := range js.StreamNames() {
			a.mail.streams[stream] = js
		}
	}
	if len(a.log.streams) == 0 || len(a.mail.streams) == 0 {
		t.Fatalf("the servers name the streams %v of the log and %v of the mail", slices.Collect(maps.Keys(a.log.streams)), slices.Collect(maps.Keys(a.mail.streams)))
	}
	logs, mails := strings.Join(log.URLs(), ","), strings.Join(second.URLs(), ",")
	process, token := s.startsAuth(keys, "BROKER_NATIVE_NATS_URLS="+mails)
	a.programs["the auth service"] = process
	a.runs("fanout", "ENVOY_FANOUT_HEALTH_PORT", "NATS_URLS="+logs, "NATIVE_NATS_URLS="+mails, "ENVOY_FANOUT_NATS_TOKEN_FILE="+s.token)
	s.comparesTheLists()
	a.runs("catchup", "ENVOY_CATCHUP_HEALTH_PORT", "ENVOY_CATCHUP_NATS_URLS="+logs, "ENVOY_CATCHUP_NATIVE_NATS_URLS="+mails, "ENVOY_CATCHUP_NATS_TOKEN_FILE="+s.token)

	s.urls, s.login = second.URLs(), append(s.login, "-log-servers="+logs)
	here := []string{"stays", "changes", "ends"}
	a.d = startDrivers(t, s, 1, (len(here)+1)*sets)
	a.d.tell(driver.AskCome)
	for _, name := range here {
		a.d.lists("the first list", name, follows("DEMO"))
		for set := range sets {
			a.here = append(a.here, fanouttest.SetName(name, set, sets))
		}
	}
	a.w = a.startsWriting(log.URLs(), token)
	return a
}

// runs starts the program cmd/<name>, and returns once it says that it is ready.
func (a *twoSets) runs(name, port string, settings ...string) {
	a.t.Helper()
	reservation, free, err := testport.Reserve(&syscall.SockaddrInet4{})
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(func() { _ = syscall.Close(reservation) })
	cmd := exec.Command(cmdtest.BuildCommand(a.t, cmdtest.Command{Name: name, Target: "github.com/sjawhar/envoy/cmd/" + name}))
	cmd.Env = append(settings, fmt.Sprintf("%s=%d", port, free))
	process := cmdtest.Start(a.t, name, cmd)
	a.programs[name], a.health[name] = process, fmt.Sprintf("http://127.0.0.1:%d/readyz", free)
	a.awaitReady(name)
}

func (a *twoSets) awaitReady(name string) {
	a.t.Helper()
	testwait.Until(a.t, name+" to be ready", func() (string, bool) {
		a.requireAllRun()
		answer, err := http.Get(a.health[name])
		if err != nil {
			return err.Error(), false
		}
		defer answer.Body.Close()
		return answer.Status, answer.StatusCode == http.StatusOK
	})
}

func (a *twoSets) requireAllRun() {
	a.t.Helper()
	for name, process := range a.programs {
		select {
		case <-process.Exited:
			said := process.Output.String()
			a.t.Fatalf("%s has ended by itself: %s\n%s", name, process.Cmd.ProcessState, said[max(0, len(said)-20_000):])
		default:
		}
	}
}

// writer writes one message after another into the log, half of them to one session and half on a topic that one set of
// sessions follows. It writes each message once: one without an answer can stand in the log or not.
type writer struct {
	stop func()

	mu    sync.Mutex
	tries int
	yes   map[string]uint64
	last  map[int]uint64
}

type letter struct {
	topic string
	body  []byte
	name  string
}

func (a *twoSets) letter(n int) letter {
	l := letter{name: id.New()}
	source, payload := "agent", ""
	if set := n / 2 % sets; n%2 == 0 {
		project := fmt.Sprintf("DEMOS%d", set)
		source, l.topic = "dispatch", contracts.DispatchIssueSubject(project, project+"-1", "comment.created")
		payload = fmt.Sprintf(`{"id":1,"type":"comment.created","issue_key":%q,"project":%q,"actor":{"kind":"user","id":"alex"},"payload":{}}`, project+"-1", project)
	} else {
		l.topic = contracts.LegacyAgentSubject(a.here[n/2%len(a.here)])
	}
	l.body, _ = json.Marshal(listenerwire.Envelope{
		EventID: l.name, Source: source, SourceEventID: l.name, Topic: l.topic, DedupeKey: l.name, IssuedAt: time.Now().UnixMilli(), PayloadSummary: l.name, TraceID: l.name, Payload: payload,
	})
	return l
}

func (a *twoSets) startsWriting(logs []string, token string) *writer {
	a.t.Helper()
	login, _ := natscred.Service(natscred.ServiceFile(token, "the test's writer"))
	conn, err := nats.Connect(strings.Join(logs, ","), login, comesBack, nats.ReconnectBufSize(-1), nats.Name("the test's writer"))
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(conn.Close)
	js := a.streams(conn)
	w := &writer{yes: map[string]uint64{}, last: map[int]uint64{}}
	over, ended := make(chan struct{}), make(chan struct{})
	w.stop = sync.OnceFunc(func() { close(over); <-ended })
	a.t.Cleanup(w.stop)
	go func() {
		defer close(ended)
		var open sync.WaitGroup
		defer open.Wait()
		next := time.NewTicker(max(50*time.Millisecond, a.away/mostWaiting))
		defer next.Stop()
		for n := 0; ; n++ {
			select {
			case <-over:
				return
			case <-next.C:
			}
			w.mu.Lock()
			w.tries++
			w.mu.Unlock()
			open.Go(func() {
				ctx, cancel := context.WithTimeout(context.Background(), noYesWithin)
				defer cancel()
				l := a.letter(n)
				if stored, err := js.Publish(l.topic, l.body, nats.Context(ctx)); err == nil {
					w.mu.Lock()
					w.yes[l.name], w.last[n] = stored.Sequence, stored.Sequence
					w.mu.Unlock()
				}
			})
		}
	}()
	return w
}

func (w *writer) counts() (tries, yes int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tries, len(w.yes)
}

// writtenFromNow is the number in the log of a message that the writer writes from now on.
func (a *twoSets) writtenFromNow() uint64 {
	a.t.Helper()
	from, _ := a.w.counts()
	return testwait.Until(a.t, "the log to take a new message", func() (uint64, bool) {
		a.requireAllRun()
		a.w.mu.Lock()
		defer a.w.mu.Unlock()
		for n, at := range a.w.last {
			if n >= from {
				return at, true
			}
		}
		return 0, false
	})
}

// readsTheMailboxes counts the copies that have come since the last time. It is false where the servers do not say now.
func (a *twoSets) readsTheMailboxes() bool {
	a.t.Helper()
	js := a.mail.streams[native.MailboxStream]
	info, err := js.StreamInfo(native.MailboxStream)
	for ; err == nil && a.next <= info.State.LastSeq; a.next++ {
		var raw *nats.RawStreamMsg
		if raw, err = js.GetMsg(native.MailboxStream, a.next); errors.Is(err, nats.ErrMsgNotFound) {
			err = nil
			continue
		} else if err != nil {
			break
		}
		header, unread := native.ParseCopyHeader(raw.Header)
		session, _, is := native.ParseSessionMailbox(raw.Subject)
		if unread != nil || !is || header.Kind != native.SessionMailCopyKindMessage {
			a.t.Fatalf("copy %d is on %s, and of the kind %q (%v)", a.next, raw.Subject, header.Kind, unread)
		}
		a.stood[mail{session, int64(header.LogSeq)}]++
	}
	return err == nil
}

// worksAgain returns once the log takes a message of the writer, each session's mailbox has one that was written from
// now on, the read service has given such a one to a session and answered the receipt for it, and each program says that
// it is ready.
func (a *twoSets) worksAgain(after string) {
	a.t.Helper()
	began := time.Now()
	from := int64(a.writtenFromNow())
	testwait.UntilPolling(a.t, 200*time.Millisecond, "each mailbox to have new mail, and the read service to answer a receipt, after "+after, func() (string, bool) {
		a.requireAllRun()
		a.readsTheMailboxes()
		without := map[string]bool{}
		for _, session := range a.here {
			without[session] = true
		}
		for m := range a.stood {
			if m.log >= from {
				delete(without, m.session)
			}
		}
		receipts := 0
		for _, line := range a.d.table(driver.MessagesFile) {
			if a.d.number(line[1]) >= from && line[3] != "" {
				receipts++
			}
		}
		return fmt.Sprintf("from message %d on, %d mailboxes have none, such as %v, and %d receipts are answered, words %v",
			from, len(without), some(slices.Sorted(maps.Keys(without))), receipts, a.d.words()), len(without) == 0 && receipts != 0
	})
	for name := range a.health {
		a.awaitReady(name)
	}
	a.t.Logf("every program works again %s after %s", time.Since(began).Round(time.Millisecond), after)
	if a.waitsForAll {
		a.d.waits("every session to have new mail after "+after, func(state driver.State) bool { return int64(state.Reached) >= from })
		a.t.Logf("every session has new mail %s after %s", time.Since(began).Round(time.Millisecond), after)
	}
}

func (s *serverSet) whole() {
	s.t.Helper()
	s.AwaitReady(s.t)
	for stream, js := range s.streams {
		testnats.AwaitStreamCopies(s.t, js, stream, 3)
	}
}

func (a *twoSets) restartsEach(of string, set *serverSet) {
	a.t.Helper()
	for i, server := range set.Servers {
		began := time.Now()
		server.Stop(a.t)
		server.Start(a.t)
		set.whole()
		a.t.Logf("server %d of %s was back after %s", i+1, of, time.Since(began).Round(time.Millisecond))
		a.worksAgain(fmt.Sprintf("the restart of server %d of %s", i+1, of))
	}
}

func (a *twoSets) goesAway(of string, set *serverSet) {
	a.t.Helper()
	for _, server := range set.Servers {
		server.Stop(a.t)
	}
	tries, yes := a.w.counts()
	got := a.d.tell(driver.AskState).Got
	testwait.Pause(a.away)
	triesAfter, yesAfter := a.w.counts()
	gotAfter := a.d.tell(driver.AskState).Got
	a.t.Logf("without %s the writer wrote %d messages, the log took %d, and the sessions got %d", of, triesAfter-tries, yesAfter-yes, gotAfter-got)
	if takes := set != a.log; takes != (yesAfter > yes) {
		a.t.Errorf("without %s the log takes messages: %t, want %t", of, !takes, takes)
	}
	began := time.Now()
	for _, server := range set.Servers {
		server.Start(a.t)
	}
	set.whole()
	a.t.Logf("%s were back after %s", of, time.Since(began).Round(time.Millisecond))
	a.worksAgain("the return of " + of)
	sessions, programs := set.signedInSince(began)
	a.t.Logf("since then %d sessions and the programs %v have signed in at %s", sessions, programs, of)
}

// signedInSince counts the sessions, and names the programs, that hold a login at the servers which began after since.
// The test's own users sign in by key and have no such name.
func (s *serverSet) signedInSince(since time.Time) (sessions int, programs []string) {
	s.t.Helper()
	names := map[string]bool{}
	for _, server := range s.Servers {
		open, err := server.Connz()
		if err != nil {
			s.t.Fatal(err)
		}
		for _, connection := range open.Conns {
			if connection.Start.After(since) {
				names[connection.AuthorizedUser] = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		kind, _, named := strings.Cut(name, "/")
		switch {
		case kind == "session":
			sessions++
		case named:
			programs = append(programs, name)
		}
	}
	return sessions, programs
}

// requireEachMessageOnce ends the writing, and requires each message that the log took, and no other, in the mailbox of
// each of its sessions once. Each session must have got its own once too, up to the newest one whose receipt is
// answered.
func (a *twoSets) requireEachMessageOnce() {
	a.t.Helper()
	a.w.stop()
	stored, err := testnats.StoredMessages(a.js, bus.Stream)
	if err != nil {
		a.t.Fatal(err)
	}
	inLog := map[string]uint64{}
	for _, m := range stored {
		var envelope listenerwire.Envelope
		direct, isDirect := strings.CutPrefix(m.Subject, contracts.LegacyAgentSubject(""))
		switch {
		case json.Unmarshal(m.Data, &envelope) != nil:
			continue
		case isDirect:
			a.d.owed[mail{direct, int64(m.Sequence)}] = true
		case envelope.Source == "dispatch":
			for _, session := range a.here {
				name, set, _ := strings.Cut(session, "-")
				if project := "DEMOS" + set; m.Subject == contracts.DispatchIssueSubject(project, project+"-1", "comment.created") {
					a.d.owed[mail{name + "-" + set, int64(m.Sequence)}] = true
				}
			}
		default:
			continue
		}
		inLog[envelope.EventID] = m.Sequence
	}
	for name, at := range a.w.yes {
		if inLog[name] != at {
			a.t.Errorf("the log said that it holds %s under %d, and has it under %d", name, at, inLog[name])
		}
	}
	testwait.UntilPolling(a.t, 200*time.Millisecond, "each mailbox to have its mail", func() (string, bool) {
		a.requireAllRun()
		whole, missing := a.readsTheMailboxes(), 0
		var one mail
		for m := range a.d.owed {
			if a.stood[m] == 0 {
				missing, one = missing+1, m
			}
		}
		return fmt.Sprintf("%d copies are missing, such as that of message %d, which the log holds, in the mailbox of %s", missing, one.log, one.session), whole && missing == 0
	})
	last := driver.AskState
	if a.waitsForAll {
		a.d.waits("every session to have its mail", func(state driver.State) bool { return state.Got >= int64(len(a.d.owed)) })
		last = driver.AskLeave
	}
	a.d.tell(last)
	if !a.readsTheMailboxes() {
		a.t.Fatal("the servers of the mail do not say what came last into the mailboxes")
	}
	got, newest := map[mail]int{}, map[string]int64{}
	for _, line := range a.d.table(driver.MessagesFile) {
		m := mail{line[0], a.d.number(line[1])}
		got[m]++
		newest[m.session] = max(newest[m.session], m.log)
	}
	a.requireOnce("the mailbox of %s has message %d %d times", a.stood, func(mail) bool { return true })
	a.requireOnce("%s got message %d %d times", got, func(m mail) bool { return a.waitsForAll || m.log <= newest[m.session] })
	tries, yes := a.w.counts()
	a.t.Logf("of %d messages the log took %d and said so for %d; each of their %d copies stands once, and the sessions have got %d", tries, len(inLog), yes, len(a.d.owed), len(got))
	a.requireAllRun()
}

func (a *twoSets) requireOnce(wrong string, came map[mail]int, due func(mail) bool) {
	a.t.Helper()
	for m, n := range came {
		if n != 1 || !a.d.owed[m] {
			a.t.Errorf(wrong+", and it is its mail: %t", m.session, m.log, n, a.d.owed[m])
		}
	}
	for m := range a.d.owed {
		if came[m] == 0 && due(m) {
			a.t.Errorf(wrong+", and the log holds it", m.session, m.log, 0)
		}
	}
}

func eachServerOfTheLogRestarts(a *twoSets)  { a.restartsEach("the log", a.log) }
func eachServerOfTheMailRestarts(a *twoSets) { a.restartsEach("the mail", a.mail) }
func theServersOfTheMailAreAway(a *twoSets)  { a.goesAway("the servers of the mail", a.mail) }
func theServersOfTheLogAreAway(a *twoSets)   { a.goesAway("the servers of the log", a.log) }

func worksOn(t *testing.T, waitsForAll bool, breaks ...func(*twoSets)) {
	t.Helper()
	began := time.Now()
	a := startTwoSets(t, waitsForAll)
	a.worksAgain("the start")
	t.Logf("everything runs after %s", time.Since(began).Round(time.Millisecond))
	for _, happens := range breaks {
		happens(a)
	}
	a.requireEachMessageOnce()
}

func TestWorkGoesOnWhileEachServerOfTheLogRestartsOfTwoSets(t *testing.T) {
	worksOn(t, false, eachServerOfTheLogRestarts)
}

func TestWorkGoesOnWhileEachServerOfTheMailRestartsOfTwoSets(t *testing.T) {
	worksOn(t, false, eachServerOfTheMailRestarts)
}

func TestWorkGoesOnAfterTheServersOfTheMailWereAwayOfTwoSets(t *testing.T) {
	worksOn(t, false, theServersOfTheMailAreAway)
}

func TestWorkGoesOnAfterTheServersOfTheLogWereAwayOfTwoSets(t *testing.T) {
	worksOn(t, false, theServersOfTheLogAreAway)
}

func TestWorkGoesOnThroughEveryBreakOfTwoSets(t *testing.T) {
	if os.Getenv(awaySetting) == "" {
		t.Skipf("all breaks in one run take minutes: set %s to how long a set of servers is away", awaySetting)
	}
	worksOn(t, true, eachServerOfTheLogRestarts, eachServerOfTheMailRestarts, theServersOfTheMailAreAway, theServersOfTheLogAreAway)
}
