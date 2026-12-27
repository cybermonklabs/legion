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
	Phase string `json:"phase"`
	Name  string `json:"name"`
	Error string `json:"error"`
}

type waitingFixture struct {
	command *exec.Cmd
	stdin   io.WriteCloser
	stderr  *bytes.Buffer
	phases  chan waitPhase
	records string
}

func waitKey(ordinal int) []register.SiteKey {
	return []register.SiteKey{{Package: fixtureLibraries + "rawparked", Function: "requests", Call: "(*github.com/nats-io/nats.go.Conn).RequestWithContext", Store: "S", Ordinal: ordinal}}
}

func TestGeneratedNativeWaitConfirmsOnlyWhatWasSent(t *testing.T) {
	fixture := loadGeneratedFixture(t, "runner")
	closed := nats.ErrConnectionClosed.Error()
	t.Run("a refused request is confirmed in its wait and an unsent one at the same call is not", func(t *testing.T) {
		t.Parallel()
		for _, tagged := range []bool{false, true} {
			_, url := testnats.StartConfig(t, refusedWaiter, nil, true)
			run := startWaiting(t, fixture, tagged, url, "denied")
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
			requireKeys(t, fixture, records, waitKey(0)...)
			requireRefusal(t, fixture, withoutExecution(t, records[0]))
		}
	})
	t.Run("a request cut off in its wait is confirmed whatever its literal's number", func(t *testing.T) {
		t.Parallel()
		for _, tagged := range []bool{false, true} {
			_, url := testnats.StartConfig(t, "", nil, true)
			arrived := make(chan string, 2)
			server, err := nats.Connect(url, nats.NoReconnect())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(server.Close)
			if _, err := server.Subscribe(streamInfoOfS, func(message *nats.Msg) { arrived <- message.Subject }); err != nil {
				t.Fatal(err)
			}
			if err := server.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			run := startWaiting(t, fixture, tagged, url, "cutoff")
			run.expect(t, waitPhase{Phase: "ready"})
			testwait.Receive(t, "the first request to reach the server", arrived)
			run.send(t, "second")
			testwait.Receive(t, "the second request to reach the server", arrived)
			run.send(t, "closing")
			run.expect(t, waitPhase{Phase: "closing"})
			if tagged {
				if ends := run.ends(t); !slices.Equal(ends, []string{"confirmed", "confirmed"}) {
					t.Fatalf("the waiting requests ended %q before their connection closed, want both confirmed", ends)
				}
				run.requireWaiting(t)
			}
			run.send(t, "finish")
			run.requireReturned(t, map[string]string{"first": closed, "second": closed})
			run.stop(t)
			if !tagged {
				run.requireNoRecords(t)
				continue
			}
			candidates, records, err := readGeneratedEvidence(run.records)
			if err != nil {
				t.Fatal(err)
			}
			requireExecutedRequests(t, fixture, generatedFixtureRun{Records: records, Candidates: candidates}, waitKey(0), waitKey(1))
		}
	})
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
		if phase.Phase != "returned" {
			t.Fatalf("the fixture reached %+v, want a returned request", phase)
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
