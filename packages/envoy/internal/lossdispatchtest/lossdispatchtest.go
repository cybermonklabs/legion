// Package lossdispatchtest is Dispatch's end of a loss of access, for a test that joins it to the secrets broker:
// the routes that the broker asks, the writes that take access away, and the sender of their notes. They run in the
// program cmd/dispatch-loss-test, which is Dispatch's own code. A program that ends before its test fails the test.
package lossdispatchtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const command = "dispatch-loss-test"

// Dispatch serves its routes at URL from New until the test ends, to a caller with Token, the broker's
// service-account token. It sends no note before SendTo. Tests that run at once can share it: SendTo and
// StopSending alone take one caller at a time.
type Dispatch struct {
	URL, Token string
	Calls      string

	skip    string
	log     *cmdtest.LockedBuffer
	process *os.Process
}

// TB is what the program's start and its calls need of a test, which a program that is no test can give too.
type TB interface {
	Helper()
	Context() context.Context
	Cleanup(func())
	Fatalf(format string, args ...any)
}

// New starts Dispatch without a sender, on a database of its own on the test's Postgres server. Without a server the
// test skips or fails, as Dispatch's own tests do.
func New(t testing.TB) *Dispatch {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: command, Target: "github.com/sjawhar/envoy/cmd/dispatch-loss-test", Flags: []string{"-tags", "testhooks"},
	})
	args := []string{"-test.parallel=1"}
	if deadline, bounded := testwait.MainDeadline(); bounded {
		args = append(args, "-test.timeout="+time.Until(deadline).String())
	}
	d := start(t, exec.CommandContext(testwait.ReadingContext(t), binary, args...))
	if d.skip != "" {
		t.Skip(d.skip)
	}
	return d
}

// On is the writes alone, by the program at binary, on the database of a Dispatch that runs elsewhere and sends
// its own notes.
func On(t TB, binary, databaseURL string) *Dispatch {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary)
	cmd.Env = append(os.Environ(), "LOSS_TEST_DATABASE_URL="+databaseURL)
	return start(t, cmd)
}

func start(t TB, cmd *exec.Cmd) *Dispatch {
	t.Helper()
	d := &Dispatch{log: &cmdtest.LockedBuffer{}}
	cmd.Stderr = d.log
	input, inputErr := cmd.StdinPipe()
	output, outputErr := cmd.StdoutPipe()
	if err := errors.Join(inputErr, outputErr); err != nil {
		t.Fatalf("join %s: %v", command, err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", command, err)
	}
	d.process = cmd.Process
	end := sync.OnceValue(func() error {
		_ = input.Close()
		return cmd.Wait()
	})
	t.Cleanup(func() {
		if err := end(); err != nil {
			t.Fatalf("%s: %v\n%s", command, err, d.log)
		}
	})
	var ready struct{ URL, Token, Calls, Skip string }
	if err := json.NewDecoder(output).Decode(&ready); err != nil {
		t.Fatalf("%s did not start: %v, %v\n%s", command, err, end(), d.log)
	}
	d.URL, d.Token, d.Calls, d.skip = ready.URL, ready.Token, ready.Calls, ready.Skip
	return d
}

func (d *Dispatch) call(t TB, answer any, name string, args ...string) {
	t.Helper()
	body, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, d.Calls+"/"+name, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %v: %s gave no answer: %v\n%s", name, args, command, err, d.log)
	}
	defer response.Body.Close()
	said, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("%s %v: %s, %v: %s", name, args, response.Status, err, said)
	}
	if err := json.Unmarshal(said, answer); err != nil {
		t.Fatalf("%s %v: read the answer %q: %v", name, args, said, err)
	}
}

func (d *Dispatch) do(t TB, name string, args ...string) {
	t.Helper()
	d.call(t, new(any), name, args...)
}

func (d *Dispatch) lose(t TB, name string, args ...string) (at time.Time) {
	t.Helper()
	d.call(t, &at, name, args...)
	return at
}

// ServeTokensOf starts a second copy of Dispatch on the same database and answers its URL. The copy takes the access
// tokens of the broker at baseURL, which it asks with the account token in tokenFile. It counts how long an answer of
// the broker holds by now, until SetClock moves that time.
func (d *Dispatch) ServeTokensOf(t TB, baseURL, tokenFile string, now time.Time) (url string) {
	t.Helper()
	d.call(t, &url, "ServeTokensOf", baseURL, tokenFile, now.Format(time.RFC3339Nano))
	return url
}

// SetClock sets the time of the copy that takes the broker's tokens.
func (d *Dispatch) SetClock(t TB, now time.Time) {
	t.Helper()
	d.do(t, "SetClock", now.Format(time.RFC3339Nano))
}

// StopRoutes ends each request that comes from now on without an answer, until StartRoutes.
func (d *Dispatch) StopRoutes(t TB) {
	t.Helper()
	d.do(t, "StopRoutes")
}

func (d *Dispatch) StartRoutes(t TB) {
	t.Helper()
	d.do(t, "StartRoutes")
}

// SendTo runs the sender of the notes against the broker at baseURL alone, with the account token in tokenFile. It
// takes the place of the sender before.
func (d *Dispatch) SendTo(t TB, baseURL, tokenFile string) {
	t.Helper()
	d.do(t, "SendTo", baseURL, tokenFile)
}

// StopSending ends the sender. The notes without the broker's yes stay for the next one, so one that the broker took
// just before can come again.
func (d *Dispatch) StopSending(t TB) {
	t.Helper()
	d.do(t, "StopSending")
}

// AwaitTold waits until the broker has said yes to each note so far.
func (d *Dispatch) AwaitTold(t TB) {
	t.Helper()
	d.do(t, "AwaitTold")
}

// AddPeople makes each person a full member who has signed in.
func (d *Dispatch) AddPeople(t TB, people ...string) {
	t.Helper()
	d.do(t, "AddPeople", people...)
}

// AddProject makes a public project whose owner is a full member. A test that wants a private one calls MakePrivate
// next, as its owner does, and that writes a note.
func (d *Dispatch) AddProject(t TB, project, owner string) {
	t.Helper()
	d.do(t, "AddProject", project, owner)
}

// AddPerson puts a person on the project's list.
func (d *Dispatch) AddPerson(t TB, project, person string) {
	t.Helper()
	d.do(t, "AddPerson", project, person)
}

// RemovePerson takes a person off the project's list. It answers the time just before the commit, as each loss below
// does, so a bound that a test counts from it is never too kind.
func (d *Dispatch) RemovePerson(t TB, project, person string) time.Time {
	t.Helper()
	return d.lose(t, "RemovePerson", project, person)
}

// SetOwner gives the project to another owner.
func (d *Dispatch) SetOwner(t TB, project, owner string) time.Time {
	t.Helper()
	return d.lose(t, "SetOwner", project, owner)
}

// MakePrivate turns the project private.
func (d *Dispatch) MakePrivate(t TB, project string) time.Time {
	t.Helper()
	return d.lose(t, "MakePrivate", project)
}

// Limit makes the person a limited member, with Dispatch's row security on.
func (d *Dispatch) Limit(t TB, person string) time.Time {
	t.Helper()
	return d.lose(t, "Limit", person)
}
