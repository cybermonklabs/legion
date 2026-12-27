//go:build storeaudit

package storesites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	register "github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const refusedWaiter = `authorization {
  users = [ { user: "waiter", password: "waiter", permissions: { publish: { allow: ">", deny: ["$JS.API.STREAM.INFO.S"] }, subscribe: ">" } } ]
}
no_auth_user: "waiter"
`

type waitPhase struct {
	Phase         string `json:"phase"`
	Name          string `json:"name"`
	Result        string `json:"result"`
	Error         string `json:"error"`
	Subscriptions int    `json:"subscriptions"`
}

type waitingFixture struct {
	command *exec.Cmd
	stdin   io.WriteCloser
	stderr  *bytes.Buffer
	phases  chan waitPhase
	records string
}

type nativeWireMessage struct {
	Subject string
	Data    []byte
	Header  nats.Header
	Reply   string
}

func captureNativeWireMessage(t *testing.T, message *nats.Msg, replies bool, inboxes map[string]bool) nativeWireMessage {
	t.Helper()
	reply := message.Reply
	if replies {
		if !strings.HasPrefix(reply, "_INBOX.") || inboxes[reply] {
			t.Fatalf("request on %s has reply %q, want a distinct _INBOX. subject", message.Subject, reply)
		}
		inboxes[reply] = true
		reply = "inbox"
	}
	header := maps.Clone(message.Header)
	for key, values := range header {
		header[key] = slices.Clone(values)
		slices.Sort(header[key])
	}
	return nativeWireMessage{Subject: message.Subject, Data: bytes.Clone(message.Data), Header: header, Reply: reply}
}

func settleNativeWire(t *testing.T, hub *testnats.Server, server *nats.Conn) {
	t.Helper()
	testwait.Until(t, "the fixture's connection to close at the server", func() (struct{}, bool) {
		connections, err := hub.Connz()
		if err != nil {
			t.Fatal(err)
		}
		return struct{}{}, connections.NumConns == 1
	})
	if err := server.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	if err := server.Barrier(func() { close(done) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the responder's wire callbacks to finish", done)
}

var rawRequests = []struct {
	name, method string
	ordinal      int
	replies      bool
	data         string
	header       nats.Header
	reply        string
}{
	{"first", "RequestWithContext", 0, true, "first", nil, "inbox"},
	{"second", "RequestWithContext", 1, true, "second", nil, "inbox"},
	{"Publish", "Publish", 0, false, "publish", nil, ""},
	{"PublishRequest", "PublishRequest", 0, false, "publish-request", nil, "unread"},
	{"PublishMsg", "PublishMsg", 0, false, "publish-msg", nats.Header{"X-Entry": {"publish-msg"}}, ""},
	{"Request", "Request", 0, true, "request", nil, "inbox"},
	{"RequestMsg", "RequestMsg", 0, true, "request-msg", nats.Header{"X-Entry": {"request-msg"}}, "inbox"},
	{"RequestMsgWithContext", "RequestMsgWithContext", 0, true, "request-msg-with-context", nats.Header{"X-Entry": {"request-msg-with-context"}}, "inbox"},
}

func rawKey(method string, ordinal int) []register.SiteKey {
	return []register.SiteKey{{Package: fixtureLibraries + "rawparked", Function: "requests", Call: "(*github.com/nats-io/nats.go.Conn)." + method, Store: "S", Ordinal: ordinal}}
}

func TestGeneratedNativeWaitConfirmsOnlyWhatWasSent(t *testing.T) {
	fixture := loadGeneratedFixture(t, "runner")
	root, err := fixture.Manifest.Root(fixture.Root)
	if err != nil {
		t.Fatal(err)
	}
	originalArchives := make([]string, len(root.OriginalArchives))
	for i, archive := range root.OriginalArchives {
		originalArchives[i] = archive.ImportPath
	}
	taggedArchives := make([]string, len(root.TaggedArchives))
	for i, archive := range root.TaggedArchives {
		taggedArchives[i] = archive.ImportPath
	}
	for _, population := range []struct {
		name  string
		paths []string
	}{{"original", originalArchives}, {"tagged", taggedArchives}} {
		for _, path := range []string{"github.com/nats-io/nats.go", "github.com/nats-io/nats.go/jetstream"} {
			if !slices.Contains(population.paths, path) {
				t.Fatalf("runner root %s has no %s archive of %s", fixture.Root, population.name, path)
			}
		}
	}
	requireImporter := func(build string, receipts []string) {
		t.Helper()
		found := false
		for _, receipt := range receipts {
			var compile struct {
				ImportPath string `json:"importpath"`
			}
			if err := json.Unmarshal([]byte(receipt), &compile); err != nil {
				t.Fatalf("decode runner's %s native importer: %v", build, err)
			}
			found = found || compile.ImportPath == "github.com/nats-io/nats.go/jetstream"
		}
		if !found {
			t.Fatalf("runner root %s has no %s JetStream importer", fixture.Root, build)
		}
	}
	foundInput := false
	for _, input := range fixture.Manifest.Inputs.Roots {
		if input.Root == fixture.Root {
			foundInput = true
			requireImporter("original", input.OriginalImporters)
			requireImporter("tagged", input.TaggedImporters)
		}
	}
	if !foundInput {
		t.Fatalf("runner manifest inputs have no root %s", fixture.Root)
	}
	closed := nats.ErrConnectionClosed.Error()
	for _, style := range []struct {
		name, suffix  string
		subscriptions int
	}{{"new", "", 1}, {"old", "-old", 5}} {
		t.Run(style.name+"/a refused request is confirmed in its wait and an unsent one at the same call is not", func(t *testing.T) {
			t.Parallel()
			for _, tagged := range []bool{false, true} {
				_, url := testnats.StartConfig(t, refusedWaiter, nil, true)
				run := startWaiting(t, fixture, tagged, url, "denied"+style.suffix)
				run.expect(t, waitPhase{Phase: "ready"})
				run.expect(t, waitPhase{Phase: "blocked", Name: "blocked"})
				run.expect(t, waitPhase{Phase: "denied"})
				if tagged {
					testwait.Until(t, "a fence to confirm the refused request in its native wait", func() (struct{}, bool) {
						run.send(t, "fence")
						run.expect(t, waitPhase{Phase: "fenced"})
						return struct{}{}, slices.Contains(run.ends(t), "confirmed")
					})
					if ends := run.ends(t); !slices.Equal(ends, []string{"", "confirmed"}) {
						t.Fatalf("the unsent and the refused request ended %q, want only the refused one confirmed", ends)
					}
					run.requireWaiting(t)
				}
				run.send(t, "finish")
				run.requireReturned(t, map[string]string{"blocked": closed, "parked": closed})
				if !tagged {
					run.stop(t)
					run.requireNoRecords(t)
					continue
				}
				testwait.Until(t, "the closed connection to drop the unsent request", func() (struct{}, bool) {
					return struct{}{}, !slices.Contains(run.ends(t), "")
				})
				run.stop(t)
				candidates, records, err := readGeneratedEvidence(run.records)
				if err != nil || len(candidates) != 2 || len(records) != 1 || candidates[0].Terminal != "dropped" || candidates[1].Terminal != "confirmed" {
					t.Fatalf("the run left %+v, error %v; want the unsent request dropped and the refused one confirmed", candidates, err)
				}
				if unsent := candidates[0].Evidence.Publication; unsent == nil || !unsent.Matched {
					t.Fatalf("the unsent request holds publication %+v, so its missing confirmation shows nothing", unsent)
				}
				requireKeys(t, fixture, records, rawKey("RequestWithContext", 0)...)
				requireRefusal(t, fixture, withoutExecution(t, records[0]))
			}
		})
		t.Run(style.name+"/a request cut off in its wait is confirmed whatever its entry and its literal's number", func(t *testing.T) {
			t.Parallel()
			var original []nativeWireMessage
			for _, tagged := range []bool{false, true} {
				hub, url := testnats.StartConfig(t, "", nil, true)
				arrived := make(chan *nats.Msg, 2*len(rawRequests))
				server := serve(t, url, streamInfoOfS, func(message *nats.Msg) { arrived <- message })
				inboxes := map[string]bool{}
				var sent []nativeWireMessage
				receive := func(phase string, i int) *nats.Msg {
					request := rawRequests[i]
					message := testwait.Receive(t, "the "+phase+" "+request.name+" to reach the server", arrived)
					wire := captureNativeWireMessage(t, message, request.replies, inboxes)
					want := nativeWireMessage{Subject: streamInfoOfS, Data: []byte(request.data), Header: request.header, Reply: request.reply}
					if !reflect.DeepEqual(wire, want) {
						t.Fatalf("%s sent %+v, want %+v", request.name, wire, want)
					}
					sent = append(sent, wire)
					return message
				}
				run := startWaiting(t, fixture, tagged, url, "cutoff"+style.suffix)
				run.expect(t, waitPhase{Phase: "ready"})
				run.send(t, "answered")
				released := map[string]string{}
				for i, request := range rawRequests {
					message := receive("answered", i)
					returned := waitPhase{Phase: "returned", Name: request.name}
					released[request.name] = ""
					if request.replies {
						if err := message.Respond([]byte("answer")); err != nil {
							t.Fatal(err)
						}
						returned.Result, released[request.name] = "answer", closed
					}
					run.expect(t, returned)
				}
				for i := range rawRequests {
					run.send(t, "next")
					receive("waiting", i)
				}
				run.send(t, "closing")
				run.expect(t, waitPhase{Phase: "closing", Subscriptions: style.subscriptions})
				if tagged {
					if ends := run.ends(t); !slices.Equal(ends, slices.Repeat([]string{"confirmed"}, 2*len(rawRequests))) {
						t.Fatalf("the answered and the waiting requests ended %q before their connection closed, want each confirmed", ends)
					}
					run.requireWaiting(t)
				}
				run.send(t, "finish")
				run.requireReturned(t, released)
				run.stop(t)
				settleNativeWire(t, hub, server)
				if extra := len(arrived); extra != 0 {
					t.Fatalf("the fixture sent %d extra wire messages", extra)
				}
				if !tagged {
					original = sent
				} else if !reflect.DeepEqual(sent, original) {
					t.Fatalf("generated wire messages %+v differ from original %+v", sent, original)
				}
				if !tagged {
					run.requireNoRecords(t)
					continue
				}
				candidates, records, err := readGeneratedEvidence(run.records)
				if err != nil {
					t.Fatal(err)
				}
				var want [][]register.SiteKey
				for _, request := range rawRequests {
					want = append(want, rawKey(request.method, request.ordinal))
				}
				requireExecutedRequests(t, fixture, generatedFixtureRun{Records: records, Candidates: candidates}, slices.Repeat(want, 2)...)
				for _, record := range records {
					requireRefusal(t, fixture, withPublication(record, nil))
				}
			}
		})
	}
}

func TestGeneratedListingPagesKeepTheirOwnRequests(t *testing.T) {
	const (
		legacy      = "(github.com/nats-io/nats.go.JetStreamManager)."
		modern      = "(github.com/nats-io/nats.go/jetstream.StreamManager)."
		streamNames = "$JS.API.STREAM.NAMES"
	)
	key := func(call, store string) register.SiteKey {
		return register.SiteKey{Package: fixtureLibraries + "rawparked", Function: "listings", Call: call, Store: store}
	}
	fixture := loadGeneratedFixture(t, "runner")
	var original []nativeWireMessage
	for _, tagged := range []bool{false, true} {
		hub, url := testnats.StartConfig(t, "", nil, true)
		arrived := make(chan *nats.Msg, 10)
		server := serve(t, url, "$JS.API.STREAM.>", func(message *nats.Msg) {
			arrived <- message
			answer := `{"config":{"name":"S"}}`
			if message.Subject == streamNames {
				answer = `{"total":2,"offset":0,"limit":1,"streams":["S"]}`
				if strings.Contains(string(message.Data), `"offset":1`) {
					answer = `{"total":2,"offset":1,"limit":1,"streams":["T"]}`
				}
			}
			_ = message.Respond([]byte(answer))
		})
		run := startWaiting(t, fixture, tagged, url, "listings")
		run.expect(t, waitPhase{Phase: "ready"})
		run.expect(t, waitPhase{Phase: "returned", Name: "listings", Result: "S T S T"})
		run.expect(t, waitPhase{Phase: "finished"})
		run.stop(t)
		settleNativeWire(t, hub, server)
		inboxes := map[string]bool{}
		var sent []nativeWireMessage
		for range 5 {
			message := testwait.Receive(t, "a listing request to reach the server", arrived)
			sent = append(sent, captureNativeWireMessage(t, message, true, inboxes))
		}
		if extra := len(arrived); extra != 0 {
			t.Fatalf("the listings sent %d extra wire messages", extra)
		}
		if !tagged {
			original = sent
		} else if !reflect.DeepEqual(sent, original) {
			t.Fatalf("generated listing requests %+v differ from original %+v", sent, original)
		}
		if !tagged {
			run.requireNoRecords(t)
			continue
		}
		candidates, records, err := readGeneratedEvidence(run.records)
		if err != nil || len(records) != len(candidates) {
			t.Fatalf("the listings left candidates %+v, error %v; want each confirmed", candidates, err)
		}
		objectSubjects(t, records, streamNames, streamNames, streamNames, streamNames, streamInfoOfS)
		for i, want := range []register.SiteKey{
			key(legacy+"StreamNames", ""), key(legacy+"StreamNames", ""),
			key(modern+"StreamNames", ""), key(modern+"StreamNames", ""), key(modern+"Stream", "S"),
		} {
			requireKeys(t, fixture, records[i:i+1], want)
			requireRefusal(t, fixture, withoutExecution(t, records[i]))
		}
	}
}

func serve(t *testing.T, url, subject string, handle nats.MsgHandler) *nats.Conn {
	t.Helper()
	server, err := nats.Connect(url, nats.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	if _, err := server.Subscribe(subject, handle); err != nil {
		t.Fatal(err)
	}
	if err := server.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return server
}

func startWaiting(t *testing.T, fixture *generatedFixture, tagged bool, url, mode string) *waitingFixture {
	t.Helper()
	binary := fixture.Original
	if tagged {
		binary = fixture.Generated
	}
	run := &waitingFixture{records: filepath.Join(t.TempDir(), "records.jsonl"), stderr: &bytes.Buffer{}, phases: make(chan waitPhase, 16)}
	run.command = exec.CommandContext(testwait.Context(t), binary, "-nats", url, "-records", run.records, "rawparked/"+mode)
	run.command.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "ENVOY_STOREAUDIT_SITES=") || strings.HasPrefix(entry, "GODEBUG=")
	})
	run.command.Stderr = run.stderr
	var err error
	if run.stdin, err = run.command.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := run.command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := run.command.Start(); err != nil {
		_ = run.stdin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if run.command.ProcessState == nil {
			_ = run.command.Process.Kill()
			_ = run.command.Wait()
		}
	})
	go func() {
		defer close(run.phases)
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			var phase waitPhase
			if err := json.Unmarshal(lines.Bytes(), &phase); err != nil {
				phase = waitPhase{Phase: "unreadable", Error: fmt.Sprintf("%s: %v", lines.Bytes(), err)}
			}
			run.phases <- phase
		}
		if err := lines.Err(); err != nil {
			run.phases <- waitPhase{Phase: "unreadable", Error: err.Error()}
		}
	}()
	return run
}

func (run *waitingFixture) send(t *testing.T, command string) {
	t.Helper()
	if _, err := io.WriteString(run.stdin, command+"\n"); err != nil {
		t.Fatalf("send %s: %v", command, err)
	}
}

func (run *waitingFixture) expect(t *testing.T, want waitPhase) {
	t.Helper()
	if got := testwait.Receive(t, "the fixture's "+want.Phase+" phase", run.phases); got != want {
		t.Fatalf("the fixture reached %+v, want %+v", got, want)
	}
}

func (run *waitingFixture) requireWaiting(t *testing.T) {
	t.Helper()
	select {
	case phase := <-run.phases:
		t.Fatalf("the fixture reached %+v before its requests were released", phase)
	default:
	}
}

func (run *waitingFixture) requireReturned(t *testing.T, want map[string]string) {
	t.Helper()
	returned := map[string]string{}
	for range want {
		phase := testwait.Receive(t, "a released request to return", run.phases)
		if phase.Phase != "returned" || phase.Result != "" {
			t.Fatalf("the fixture reached %+v, want a request returned with no reply", phase)
		}
		returned[phase.Name] = phase.Error
	}
	if !maps.Equal(returned, want) {
		t.Fatalf("the requests returned %v, want %v", returned, want)
	}
	run.expect(t, waitPhase{Phase: "finished"})
}

func (run *waitingFixture) stop(t *testing.T) {
	t.Helper()
	run.send(t, "exit")
	testwait.Until(t, "the fixture to close its output", func() (struct{}, bool) {
		select {
		case phase, open := <-run.phases:
			if open {
				t.Fatalf("the fixture reached %+v after its last request returned", phase)
			}
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	if err := run.command.Wait(); err != nil {
		t.Fatalf("the fixture failed: %v; stderr %s", err, run.stderr)
	}
}

func (run *waitingFixture) ends(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(run.records)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var ends []string
	at := map[uint64]int{}
	for line := range bytes.Lines(data) {
		if !bytes.HasSuffix(line, []byte("\n")) {
			break
		}
		var event struct {
			ID    uint64 `json:"id"`
			Event string `json:"event"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		switch event.Event {
		case "candidate":
			at[event.ID] = len(ends)
			ends = append(ends, "")
		case "confirmed", "dropped":
			ends[at[event.ID]] = event.Event
		}
	}
	return ends
}

func (run *waitingFixture) requireNoRecords(t *testing.T) {
	t.Helper()
	if data, err := os.ReadFile(run.records); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the untagged build recorded %s, error %v", data, err)
	}
}
