//go:build natslive

package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	d         *drivers
	w         *writer
	here      []string
	away      time.Duration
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

func startTwoSets(t *testing.T) *twoSets {
	t.Helper()
	zero := time.Now()
	mark := func(what string) { t.Logf("DEBUG %s: %s", what, time.Since(zero).Round(time.Millisecond)) }
	keys := testnats.NewCalloutKeys(t)
	s, log := startServersFor(t, testnats.StartClusterOnDiskWithSeed, keys, "$JS.>", "$KV.>")
	mark("log servers")

	layout, err := natslayout.Declared(natslayout.StepNative, natslayout.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	seeds, makers := map[string]string{}, map[string]string{}
	for _, account := range []string{natslayout.MailboxesAccount, natslayout.StoreAccount} {
		seeds[account], makers[account] = testnats.User(t)
	}
	mail := testnats.StartClusterOnDiskWithSeed(t, 3, nativeConfig(t, keys, makers), seeds[natslayout.MailboxesAccount])
	s.native = map[string]*nats.Conn{}
	for _, account := range layout.Accounts {
		if seeds[account.Name] == "" {
			continue
		}
		conn, err := testnats.ConnectSeed(t, mail.URL(), seeds[account.Name], comesBack)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		for _, stream := range account.JetStream.Streams {
			s.native[stream] = conn
		}
	}
	mark("mail servers")
	s.makesStores(64 << 20)
	mark("stores")

	a := &twoSets{
		servers: s, programs: map[string]*cmdtest.Process{}, away: time.Duration(setting(t, awaySetting, 3)) * time.Second,
		log: &serverSet{log, t, map[string]nats.JetStreamContext{}}, mail: &serverSet{mail, t, map[string]nats.JetStreamContext{}},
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
	logs, mails := strings.Join(log.URLs(), ","), strings.Join(mail.URLs(), ",")
	process, token := s.startsAuth(keys, "BROKER_NATIVE_NATS_URLS="+mails)
	a.programs["the auth service"] = process
	mark("auth")
	a.runs("fanout", "ENVOY_FANOUT_HEALTH_PORT", "NATS_URLS="+logs, "NATIVE_NATS_URLS="+mails, "ENVOY_FANOUT_NATS_TOKEN_FILE="+s.token)
	s.comparesTheLists()
	mark("fanout")
	a.runs("catchup", "ENVOY_CATCHUP_HEALTH_PORT", "ENVOY_CATCHUP_NATS_URLS="+logs, "ENVOY_CATCHUP_NATIVE_NATS_URLS="+mails, "ENVOY_CATCHUP_NATS_TOKEN_FILE="+s.token)

	mark("catchup")
	s.urls, s.login = mail.URLs(), append(s.login, "-log-servers="+logs)
	here := []string{"stays", "changes", "ends"}
	a.d = startDrivers(t, s, 1, (len(here)+1)*sets)
	a.d.tell(driver.AskCome)
	for _, name := range here {
		a.d.lists("the first list", name, follows("DEMO"))
		for set := range sets {
			a.here = append(a.here, fanouttest.SetName(name, set, sets))
		}
	}
	mark("driver")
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
	a.programs[name] = process
	testwait.Until(a.t, name+" to be ready", func() (string, bool) {
		a.requireAllRun()
		answer, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/readyz", free))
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

// worksAgain returns once each session has a message of the writer that was written from now on, and the read service
// has answered its receipt.
func (a *twoSets) worksAgain(after string) {
	a.t.Helper()
	began := time.Now()
	from := a.writtenFromNow()
	a.t.Logf("DEBUG %s yes for %d after %s", time.Now().UTC().Format("15:04:05.000"), from, time.Since(began).Round(time.Millisecond))
	told := time.Now()
	testwait.UntilPolling(a.t, 200*time.Millisecond, "each session to have new mail and the answer to its receipt after "+after, func() ([]string, bool) {
		a.requireAllRun()
		a.d.tell(driver.AskState)
		lacks := slices.Clone(a.here)
		unread := slices.Clone(a.here)
		for _, line := range a.d.table(driver.MessagesFile) {
			if at := slices.Index(unread, line[0]); at >= 0 && uint64(a.d.number(line[1])) >= from {
				unread = slices.Delete(unread, at, at+1)
			}
			if at := slices.Index(lacks, line[0]); at >= 0 && uint64(a.d.number(line[1])) >= from && line[3] != "" {
				lacks = slices.Delete(lacks, at, at+1)
			}
		}
		if time.Since(told) > 2*time.Second {
			told = time.Now()
			a.t.Logf("DEBUG %s %d lack a message %v, %d a receipt %v, words %v", told.UTC().Format("15:04:05.000"), len(unread), some(unread), len(lacks), some(lacks), a.d.words())
		}
		return lacks, len(lacks) == 0
	})
	a.slowest(from)
	a.t.Logf("every program works again %s after %s", time.Since(began).Round(time.Millisecond), after)
}

func (a *twoSets) slowest(from uint64) {
	js, seen := a.mail.streams["ENVOY_MAILBOXES"], map[string]bool{}
	first := time.Time{}
	if m, err := a.js.GetMsg(bus.Stream, from); err == nil {
		first = m.Time
	}
	for _, line := range a.d.table(driver.MessagesFile) {
		if seen[line[0]] || uint64(a.d.number(line[1])) < from {
			continue
		}
		seen[line[0]] = true
		got := time.Unix(0, a.d.number(line[2]))
		if got.Sub(first) < 4*time.Second {
			continue
		}
		inLog, err := a.js.GetMsg(bus.Stream, uint64(a.d.number(line[1])))
		copied, err2 := js.GetMsg("ENVOY_MAILBOXES", uint64(a.d.number(line[5])))
		if err != nil || err2 != nil {
			a.t.Logf("DEBUG-SLOW %v %v %v", line, err, err2)
			continue
		}
		a.t.Logf("DEBUG-SLOW %s message %s: in the log %s, in the mailbox %s, at the session %s", line[0], line[1], inLog.Time.Format("05.000"), copied.Time.Format("05.000"), got.UTC().Format("05.000"))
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
	began := time.Now()
	for _, server := range set.Servers {
		server.Start(a.t)
	}
	set.whole()
	a.t.Logf("%s were back after %s", of, time.Since(began).Round(time.Millisecond))
	a.worksAgain("the return of " + of)
}

// requireEachMessageOnce ends the writing, and requires each message that the log took, and no other, at each of its
// sessions once.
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
	a.d.haveAll()
	times := map[mail]int{}
	for _, line := range a.d.table(driver.MessagesFile) {
		times[mail{line[0], a.d.number(line[1])}]++
	}
	for m, n := range times {
		if n != 1 {
			a.t.Errorf("%s got message %d %d times", m.session, m.log, n)
		}
	}
	tries, yes := a.w.counts()
	a.t.Logf("of %d messages the log took %d and said so for %d; each of their %d copies came once", tries, len(inLog), yes, len(a.d.owed))
	a.requireAllRun()
}

func TestEveryProgramWorksAgainAfterServersOfTwoSetsWereAway(t *testing.T) {
	began := time.Now()
	a := startTwoSets(t)
	t.Cleanup(func() {
		for name, process := range a.programs {
			t.Logf("DEBUG-OUT %s\n%s", name, process.Output.String())
		}
		for _, record := range a.d.records {
			for _, name := range []string{driver.LogFile, driver.WordsFile, driver.SignInsFile} {
				raw, _ := os.ReadFile(record + "/" + name)
				t.Logf("DEBUG-OUT %s\n%s", name, raw)
			}
		}
	})
	a.worksAgain("the start")
	t.Logf("everything runs after %s", time.Since(began).Round(time.Millisecond))
	a.restartsEach("the log", a.log)
	a.restartsEach("the mail", a.mail)
	a.goesAway("the servers of the mail", a.mail)
	a.goesAway("the servers of the log", a.log)
	a.requireEachMessageOnce()
}
