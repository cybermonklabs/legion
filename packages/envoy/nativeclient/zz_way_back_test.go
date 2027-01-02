//go:build natslive

package nativeclient_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove/sessionmovetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	wayTool   = "the-token-of-the-tool"
	wayClient = "the-token-of-the-clients"

	letterSummary = "Envoy changed how your session gets its messages"
)

type wayBack struct {
	*realMail
	listener *listenertest.Listener
	signIn   *httptest.Server
	sign     *sessionmovetest.SignIn
	token    string

	names   []string
	mu      sync.Mutex
	records []string
	open    bool
	atClose int
	client  *listenertest.StandIn
	heard   []string
}

func (w *wayBack) registers() (int, string) {
	raw, _ := json.Marshal(map[string]any{"session_id": mySession, "self_subscribed": true, "topics": w.names, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}})
	request, _ := http.NewRequest(http.MethodPost, w.listener.URL+"/v1/interests/subscribe", bytes.NewReader(raw))
	request.Header.Set("Authorization", "Bearer "+wayClient)
	request.Header.Set("Content-Type", "application/json")
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer answer.Body.Close()
	text, _ := io.ReadAll(answer.Body)
	return answer.StatusCode, string(text)
}

func (w *wayBack) command(args ...string) (out, errout string, code int) {
	w.t.Helper()
	return w.commandFor(mySession, args...)
}

func (w *wayBack) commandFor(session string, args ...string) (out, errout string, code int) {
	w.t.Helper()
	began := time.Now()
	c := exec.CommandContext(w.t.Context(), cmdtest.BuildCommand(w.t, cmdtest.Command{Name: "envoy-admin", Dir: "../cmd/envoy-admin"}), append([]string{
		"session", "move", session, "--servers", strings.Join(w.urls, ","), "--sign-in-url", w.signIn.URL, "--token-file", w.token}, args...)...)
	var o, e bytes.Buffer
	c.Stdout, c.Stderr = &o, io.MultiWriter(&e, saidNow{w.t})
	_ = c.Run()
	w.t.Logf("COMMAND %v ended with %d after %s\nstdout:\n%s\nstderr:\n%s", args, c.ProcessState.ExitCode(), time.Since(began).Round(time.Second), o.String(), e.String())
	return o.String(), e.String(), c.ProcessState.ExitCode()
}

func (w *wayBack) hears() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.heard)
}

func startWayBack(t *testing.T) *wayBack {
	w := &wayBack{names: []string{acmeTopic}, realMail: startRealMail(t), token: filepath.Join(t.TempDir(), "tool-token")}
	if err := os.WriteFile(w.token, []byte(wayTool), 0o600); err != nil {
		t.Fatal(err)
	}
	w.sign = sessionmovetest.NewSignIn(time.Now, 0)
	w.sign.Session, w.sign.Token, w.sign.Words = mySession, wayTool, "words-of-a-refusal"
	w.signIn = httptest.NewServer(w.sign)
	t.Cleanup(w.signIn.Close)
	env := []string{bus.NkeySeedEnvVar + "=" + w.adminSeed, bus.ReplicasEnvVar + "=3", consumernames.ModeEnvVar + "=" + string(consumernames.ModeFixed)}
	w.listener = listenertest.Start(t, listenertest.Options{NATSURL: w.urls[0], MachineID: "moves-a", Token: wayClient, Env: env})
	t.Cleanup(func() {
		if t.Failed() {
			lines := strings.Split(w.listener.Output.String(), "\n")
			t.Logf("the listener logged:\n%s", strings.Join(lines[max(0, len(lines)-60):], "\n"))
		}
	})
	if _, err := w.js.Subscribe("$KV."+native.TransfersBucket+".>", func(m *nats.Msg) {
		record, err := native.DecodeTransfer(m.Data)
		if err != nil {
			t.Errorf("a record that the command wrote cannot be read: %v", err)
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		isOpen := record.State == native.TransferOpen
		if w.open && !isOpen {
			w.atClose = len(w.heard)
		}
		w.open = isOpen
		w.records = append(w.records, string(m.Data))
	}, nats.BindStream("KV_"+native.TransfersBucket), nats.OrderedConsumer()); err != nil {
		t.Fatal(err)
	}
	w.client = listenertest.StartStandIn(t, w.admin, mySession, listenertest.Done)
	go func() {
		for t.Context().Err() == nil {
			frame := w.client.Next(t)
			var envelope struct {
				PayloadSummary string `json:"payload_summary"`
				Payload        string `json:"payload"`
			}
			_ = json.Unmarshal(frame.Msg.Data, &envelope)
			w.mu.Lock()
			w.heard = append(w.heard, envelope.PayloadSummary)
			if strings.HasPrefix(envelope.PayloadSummary, letterSummary) {
				t.Logf("THE LETTER came at %s:\n%s", time.Now().UTC().Format(time.TimeOnly), envelope.Payload)
			}
			if w.open {
				t.Errorf("the old side delivered %q while the move was open", envelope.PayloadSummary)
			}
			w.mu.Unlock()
		}
	}()
	return w
}

func TestWayBackWithTheRealReadService(t *testing.T) {
	w := startWayBack(t)
	w.awaits("the old side serves the session", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	info, err := w.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the log takes %q", info.Config.Subjects)
	w.comments("ACME", "before the move")
	w.awaits("the old side delivers", func() bool { return slices.Equal(w.hears(), []string{"before the move"}) })

	stop := make(chan struct{})
	var beats sync.WaitGroup
	beats.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
				w.registers()
			}
		}
	})
	t.Cleanup(func() { close(stop); beats.Wait() })

	time.Sleep(65 * time.Second)
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the move to native ended with %d", code)
	}
	*w.mine.rights.PathChange = 1
	p := w.program(w.mine)
	p.answers(func(text string) *nativeclient.Answer {
		if text == "unread on native" {
			return nil
		}
		return &nativeclient.Handled
	})
	p.start()
	p.follows(acmeTopic)
	w.comments("ACME", "finished on native")
	p.gets("finished on native")
	p.confirms(p.gotAsStored("finished on native"))
	w.comments("ACME", "unread on native")
	p.gets("finished on native", "unread on native")
	if heard := w.hears(); !slices.Equal(heard, []string{"before the move"}) {
		t.Errorf("the old side delivered %q while native served", heard)
	}

	dry, _, code := w.command("--to", "legacy", "--check")
	if code != 0 || !strings.Contains(dry, "1") {
		t.Errorf("the dry run ended with %d and\n%s", code, dry)
	}
	before := len(w.records)
	out, _, code := w.command("--to", "legacy")
	if code != 0 {
		t.Fatalf("the move back ended with %d and\n%s", code, out)
	}
	w.awaits("the old side delivers the unread message", func() bool { return slices.Contains(w.hears(), "unread on native") })
	if l := w.list(mySession); l.Ended != "move" {
		t.Errorf("the service holds the list %+v, want it ended by the move", l)
	}
	entries := w.logged(native.SessionListPrefix + mySession)
	last := entries[len(entries)-1]
	entry, err := listentry.Decode(last.Header, last.Data)
	if err != nil || entry.Kind() != listentry.MoveEnd || entry.List.LeftBy == nil || *entry.List.LeftBy != 2 {
		t.Errorf("the last list entry is %+v (%v), want the end by the move 2", entry, err)
	}
	w.comments("ACME", "after the way back")
	w.awaits("the old side delivers what comes later", func() bool { return slices.Contains(w.hears(), "after the way back") })
	letters := func() (n int) {
		for _, text := range w.hears() {
			if strings.HasPrefix(text, letterSummary) {
				n++
			}
		}
		return n
	}
	for deadline := time.Now().Add(100 * time.Second); letters() == 0 && time.Now().Before(deadline); {
		time.Sleep(time.Second)
	}
	again, _, code := w.command("--to", "legacy")
	t.Logf("THE SAME COMMAND AGAIN ended with %d: %q", code, again)
	stranger := "01a2a80a-e8ad-7241-9081-1218b905feff"
	used := w.signIn
	fresh := sessionmovetest.NewSignIn(time.Now, 0)
	fresh.Session, fresh.Token, fresh.Words = stranger, wayTool, "words-of-a-refusal"
	w.signIn = httptest.NewServer(fresh)
	never, _, code := w.commandFor(stranger, "--to", "legacy")
	w.signIn.Close()
	w.signIn = used
	t.Logf("A SESSION THAT NEVER MOVED ended with %d: %q", code, never)
	time.Sleep(45 * time.Second)
	for _, line := range strings.Split(w.listener.Output.String(), "\n") {
		if strings.Contains(line, "came back") || strings.Contains(line, "its return") {
			t.Logf("LISTENER %s", line)
		}
	}
	if n := letters(); n != 1 {
		t.Errorf("the session got %d letters, want 1", n)
	}
	heard := w.hears()
	if slices.Contains(heard, "finished on native") {
		t.Errorf("the old side delivered what native had finished: %q", heard)
	}
	p.host.got("finished on native", "unread on native")
	t.Logf("THE OLD SIDE delivered, in order: %q", heard)
	t.Logf("THE NEW SIDE delivered, in order: %q", p.host.texts())
	for i, record := range w.records {
		t.Logf("RECORD %d (way back from %d): %s", i, before, record)
	}
}

func TestWayBackWhileTheReadServiceIsStopped(t *testing.T) {
	w := startWayBack(t)
	w.awaits("the old side serves the session", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	info, err := w.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the log takes %q", info.Config.Subjects)
	w.comments("ACME", "before the move")
	w.awaits("the old side delivers", func() bool { return slices.Equal(w.hears(), []string{"before the move"}) })

	stop := make(chan struct{})
	var beats sync.WaitGroup
	beats.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
				w.registers()
			}
		}
	})
	t.Cleanup(func() { close(stop); beats.Wait() })

	time.Sleep(65 * time.Second)
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the move to native ended with %d", code)
	}
	*w.mine.rights.PathChange = 1
	p := w.program(w.mine)
	p.answers(func(text string) *nativeclient.Answer {
		if text == "unread on native" {
			return nil
		}
		return &nativeclient.Handled
	})
	p.start()
	p.follows(acmeTopic)
	w.comments("ACME", "finished on native")
	p.gets("finished on native")
	p.confirms(p.gotAsStored("finished on native"))
	w.comments("ACME", "unread on native")
	p.gets("finished on native", "unread on native")
	if heard := w.hears(); !slices.Equal(heard, []string{"before the move"}) {
		t.Errorf("the old side delivered %q while native served", heard)
	}

	w.stopsTheService()
	t.Log("THE READ SERVICE IS STOPPED")
	w.command("--to", "legacy", "--check")
	_, _, code := w.command("--to", "legacy")
	w.mu.Lock()
	written := len(w.records)
	w.mu.Unlock()
	t.Logf("WITHOUT THE FLAG ended with %d, and %d records stand", code, written)
	type ended struct {
		out  string
		code int
	}
	over := make(chan ended, 1)
	go func() {
		out, _, code := w.command("--to", "legacy", "--without-stores")
		over <- ended{out, code}
	}()
	var flagged *ended
	select {
	case e := <-over:
		flagged = &e
	case <-time.After(150 * time.Second):
	}
	t.Logf("WITH THE FLAG after 150 s: %+v; the old side has delivered %q", flagged, w.hears())
	w.startsTheService()
	t.Log("THE READ SERVICE RUNS AGAIN")
	if flagged == nil {
		e := <-over
		flagged = &e
	}
	if flagged.code != 0 {
		if _, _, code := w.command("--to", "legacy"); code != 0 {
			t.Errorf("the same command after the return of the service ended with %d", code)
		}
	}
	w.awaits("the old side delivers the unread message", func() bool { return slices.Contains(w.hears(), "unread on native") })
	w.comments("ACME", "after the way back")
	w.awaits("the old side delivers what comes later", func() bool { return slices.Contains(w.hears(), "after the way back") })
	time.Sleep(45 * time.Second)
	t.Logf("THE OLD SIDE delivered, in order: %q", w.hears())
	t.Logf("THE LIST ended by %q", w.list(mySession).Ended)
}

func TestWayBackNamesASubagentsMail(t *testing.T) {
	w := startWayBack(t)
	w.awaits("the old side serves the session", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	info, err := w.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the log takes %q", info.Config.Subjects)
	w.comments("ACME", "before the move")
	w.awaits("the old side delivers", func() bool { return slices.Equal(w.hears(), []string{"before the move"}) })

	stop := make(chan struct{})
	var beats sync.WaitGroup
	beats.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
				w.registers()
			}
		}
	})
	t.Cleanup(func() { close(stop); beats.Wait() })

	time.Sleep(65 * time.Second)
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the move to native ended with %d", code)
	}
	*w.mine.rights.PathChange = 1
	p := w.program(w.mine)
	p.answers(func(text string) *nativeclient.Answer {
		if text == "unread on native" {
			return nil
		}
		return &nativeclient.Handled
	})
	p.start()
	p.follows(acmeTopic)
	w.comments("ACME", "finished on native")
	p.gets("finished on native")
	p.confirms(p.gotAsStored("finished on native"))
	w.comments("ACME", "unread on native")
	p.gets("finished on native", "unread on native")
	if heard := w.hears(); !slices.Equal(heard, []string{"before the move"}) {
		t.Errorf("the old side delivered %q while native served", heard)
	}

	w.writesToSubagent("early", "to a subagent before the way back")
	w.stopsTheService()
	t.Log("THE READ SERVICE IS STOPPED")
	w.command("--to", "legacy", "--check")
	_, _, code := w.command("--to", "legacy")
	w.mu.Lock()
	written := len(w.records)
	w.mu.Unlock()
	t.Logf("WITHOUT THE FLAG ended with %d, and %d records stand", code, written)
	type ended struct {
		out  string
		code int
	}
	over := make(chan ended, 1)
	go func() {
		out, _, code := w.command("--to", "legacy", "--without-stores")
		over <- ended{out, code}
	}()
	var flagged *ended
	select {
	case e := <-over:
		flagged = &e
	case <-time.After(75 * time.Second):
	}
	w.writesToSubagent("late", "to a subagent after the close")
	select {
	case e := <-over:
		flagged = &e
	case <-time.After(75 * time.Second):
	}
	t.Logf("WITH THE FLAG after 150 s: %+v; the old side has delivered %q", flagged, w.hears())
	w.startsTheService()
	t.Log("THE READ SERVICE RUNS AGAIN")
	if flagged == nil {
		e := <-over
		flagged = &e
	}
	if flagged.code != 0 {
		if _, _, code := w.command("--to", "legacy"); code != 0 {
			t.Errorf("the same command after the return of the service ended with %d", code)
		}
	}
	w.awaits("the old side delivers the unread message", func() bool { return slices.Contains(w.hears(), "unread on native") })
	w.comments("ACME", "after the way back")
	w.awaits("the old side delivers what comes later", func() bool { return slices.Contains(w.hears(), "after the way back") })
	time.Sleep(45 * time.Second)
	t.Logf("THE OLD SIDE delivered, in order: %q", w.hears())
	w.mu.Lock()
	t.Logf("LAST RECORD %s", w.records[len(w.records)-1])
	w.mu.Unlock()
	t.Logf("THE LIST ended by %q", w.list(mySession).Ended)
}

func subagentOf(parent, child string) string {
	return native.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(parent)) + "~" + child
}

func (w *wayBack) writesToSubagent(child, text string) {
	w.t.Helper()
	address := subagentOf(mySession, child)
	subject := contracts.LegacyAgentSubject(address)
	if owner, ok := contracts.TaskSubagentTopicOwner(subject); !ok || owner != mySession {
		w.t.Fatalf("%s is not read as a subagent of the session: %q", subject, owner)
	}
	raw, _ := json.Marshal(map[string]any{"event_id": "e-" + child, "source": "agent", "source_event_id": "e-" + child, "topic": subject, "dedupe_key": "agent.e-" + child, "issued_at": time.Now().UnixMilli(), "payload_summary": text, "payload": text, "trace_id": "t-" + child})
	ack, err := w.js.Publish(subject, raw)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Logf("MAIL FOR %s is message %d (%s)", address, ack.Sequence, text)
}

func TestWayBackOfAnAgentThatWasAwayTooLong(t *testing.T) {
	w := startWayBack(t)
	w.awaits("the old side serves the session", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	info, err := w.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the log takes %q", info.Config.Subjects)
	w.comments("ACME", "before the move")
	w.awaits("the old side delivers", func() bool { return slices.Equal(w.hears(), []string{"before the move"}) })

	stop := make(chan struct{})
	var beats sync.WaitGroup
	beats.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
				w.registers()
			}
		}
	})
	t.Cleanup(func() { close(stop); beats.Wait() })

	time.Sleep(65 * time.Second)
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the move to native ended with %d", code)
	}
	*w.mine.rights.PathChange = 1
	p := w.program(w.mine)
	p.answers(func(text string) *nativeclient.Answer {
		if text == "unread on native" {
			return nil
		}
		return &nativeclient.Handled
	})
	p.start()
	p.follows(acmeTopic)
	p.wishes(opsTopic, false)
	p.follows(acmeTopic, opsTopic)
	p.wishes(acmeTopic, true)
	p.follows(opsTopic)
	w.comments("OPS", "finished on native")
	p.gets("finished on native")
	p.confirms(p.gotAsStored("finished on native"))
	p.Stop(testnats.Context(t))
	t.Logf("THE AGENT IS AWAY, and its last list follows %q", w.list(mySession).Topics)
	listed := w.logged(native.SessionListPrefix + mySession)
	lastList := listed[len(listed)-1].Sequence
	state, err := w.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	usual := state.Config
	short := usual
	short.MaxAge, short.Duplicates = 30*time.Second, min(usual.Duplicates, 30*time.Second)
	time.Sleep(15 * time.Second)
	w.comments("OPS", "while it was away")
	if _, err := w.js.UpdateStream(&short); err != nil {
		t.Fatal(err)
	}
	left := state
	for deadline := time.Now().Add(40 * time.Second); left.State.FirstSeq <= lastList && time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
		if left, err = w.js.StreamInfo(bus.Stream); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.js.UpdateStream(&usual); err != nil {
		t.Fatal(err)
	}
	if left, err = w.js.StreamInfo(bus.Stream); err != nil {
		t.Fatal(err)
	}
	t.Logf("THE LOG had %d to %d, and has %d to %d, the oldest from %s; %d list entries are left", state.State.FirstSeq, state.State.LastSeq, left.State.FirstSeq, left.State.LastSeq, left.State.FirstTime.Format(time.RFC3339), len(w.logged(native.SessionListPrefix+mySession)))
	w.command("--to", "legacy", "--check")
	if _, _, code := w.command("--to", "legacy"); code != 0 {
		t.Fatalf("the move back ended with %d", code)
	}
	isLetter := func(text string) bool { return strings.HasPrefix(text, letterSummary) }
	for deadline := time.Now().Add(100 * time.Second); !slices.ContainsFunc(w.hears(), isLetter) && time.Now().Before(deadline); {
		time.Sleep(time.Second)
	}
	w.mu.Lock()
	last := w.records[len(w.records)-1]
	w.mu.Unlock()
	t.Logf("LAST RECORD %s", last)
	t.Logf("THE OLD SIDE delivered, in order: %q", w.hears())
	if !slices.ContainsFunc(w.hears(), isLetter) {
		t.Error("the agent got no letter")
	}
}

func TestWayBackTakesTheLastTopicsAndSendsNoLetter(t *testing.T) {
	w := startWayBack(t)
	w.awaits("the old side serves the session", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	info, err := w.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the log takes %q", info.Config.Subjects)
	w.comments("ACME", "before the move")
	w.awaits("the old side delivers", func() bool { return slices.Equal(w.hears(), []string{"before the move"}) })

	w.names = []string{}
	stop := make(chan struct{})
	var beats sync.WaitGroup
	beats.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
				w.registers()
			}
		}
	})
	t.Cleanup(func() { close(stop); beats.Wait() })

	time.Sleep(65 * time.Second)
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the move to native ended with %d", code)
	}
	*w.mine.rights.PathChange = 1
	p := w.program(w.mine)
	p.answers(func(text string) *nativeclient.Answer {
		if text == "unread on native" {
			return nil
		}
		return &nativeclient.Handled
	})
	p.start()
	p.follows(acmeTopic)
	p.wishes(opsTopic, false)
	p.follows(acmeTopic, opsTopic)
	p.wishes(acmeTopic, true)
	p.follows(opsTopic)
	w.comments("OPS", "finished on native")
	p.gets("finished on native")
	p.confirms(p.gotAsStored("finished on native"))
	time.Sleep(5 * time.Second)
	out, _, code := w.command("--to", "legacy", "--check")
	if code != 0 || strings.Contains(out, "stays behind") {
		t.Errorf("the dry run ended with %d and %q", code, out)
	}
	if out, _, code = w.command("--to", "legacy"); code != 0 || strings.Contains(out, "stays behind") {
		t.Errorf("the move back ended with %d and %q", code, out)
	}
	w.comments("ACME", "on the topic that it ended")
	w.comments("OPS", "on the topic that it followed last")
	w.awaits("the old side delivers on the last topic", func() bool { return slices.Contains(w.hears(), "on the topic that it followed last") })
	time.Sleep(90 * time.Second)
	t.Logf("THE OLD SIDE delivered, in order: %q", w.hears())
	if want := []string{"before the move", "on the topic that it followed last"}; !slices.Equal(w.hears(), want) {
		t.Errorf("the old side delivered %q, want %q", w.hears(), want)
	}
	w.mu.Lock()
	t.Logf("LAST RECORD %s", w.records[len(w.records)-1])
	w.mu.Unlock()
}

func TestWayBackNamesATopicThatTheOldPathDoesNotBring(t *testing.T) {
	w := startWayBack(t)
	w.awaits("the old side serves the session", func() bool { code, _ := w.registers(); return code == http.StatusOK })
	info, err := w.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the log takes %q", info.Config.Subjects)
	w.comments("ACME", "before the move")
	w.awaits("the old side delivers", func() bool { return slices.Equal(w.hears(), []string{"before the move"}) })

	w.names = []string{}
	stop := make(chan struct{})
	var beats sync.WaitGroup
	beats.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
				w.registers()
			}
		}
	})
	t.Cleanup(func() { close(stop); beats.Wait() })

	time.Sleep(65 * time.Second)
	if _, _, code := w.command("--to", "native"); code != 0 {
		t.Fatalf("the move to native ended with %d", code)
	}
	*w.mine.rights.PathChange = 1
	p := w.program(w.mine)
	p.answers(func(text string) *nativeclient.Answer {
		if text == "unread on native" {
			return nil
		}
		return &nativeclient.Handled
	})
	p.start()
	p.follows(acmeTopic)
	p.wishes("notifications.>", false)
	p.follows(acmeTopic, "notifications.>")
	w.comments("OPS", "finished on native")
	p.gets("finished on native")
	p.confirms(p.gotAsStored("finished on native"))
	time.Sleep(5 * time.Second)
	if out, _, code := w.command("--to", "legacy", "--check"); code != 0 || !strings.Contains(out, "notifications.>") {
		t.Errorf("the dry run ended with %d and does not name the topic: %q", code, out)
	}
	if out, _, code := w.command("--to", "legacy"); code != 0 || !strings.Contains(out, "notifications.>") {
		t.Errorf("the move back ended with %d and does not name the topic: %q", code, out)
	}
	w.comments("ACME", "on the topic that the old path brings")
	w.comments("OPS", "on the topic that it does not bring")
	w.awaits("the old side delivers", func() bool { return slices.Contains(w.hears(), "on the topic that the old path brings") })
	time.Sleep(90 * time.Second)
	t.Logf("THE OLD SIDE delivered, in order: %q", w.hears())
	status, answer := w.registers()
	t.Logf("THE REGISTRATION answers %d %s", status, answer)
	w.mu.Lock()
	t.Logf("LAST RECORD %s", w.records[len(w.records)-1])
	w.mu.Unlock()
	if len(w.hears()) != 3 {
		t.Errorf("the old side delivered %q, want the two comments and one letter", w.hears())
	}
}

type saidNow struct{ t *testing.T }

func (s saidNow) Write(line []byte) (int, error) {
	s.t.Logf("NOW %s: %s", time.Now().UTC().Format("15:04:05"), strings.TrimSpace(string(line)))
	return len(line), nil
}
