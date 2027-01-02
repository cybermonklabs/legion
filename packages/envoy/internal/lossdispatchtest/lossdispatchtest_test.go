package lossdispatchtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	olga  = "olga@example.com"
	carol = "carol@example.com"
	dave  = "dave@example.com"
)

func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write a token file: %v", err)
	}
	return path
}

// The broker's own client asks, so the routes and the stop are what the broker meets.
func TestTheBrokersClientIsAnswered(t *testing.T) {
	t.Parallel()
	d := New(t)
	d.AddPeople(t, olga, carol)
	d.AddProject(t, "PRIV", olga)
	d.AddPerson(t, "PRIV", carol)
	d.MakePrivate(t, "PRIV")
	client := projectaccess.New(d.URL, ciphertoken.NewAccountToken("the test's token file", tokenFile(t, d.Token)), http.DefaultClient)
	sees := func() (bool, error) {
		answer, err := client.Access(projectaccess.Fresh(t.Context()), "PRIV", carol)
		return answer.Visible, err
	}

	if visible, err := sees(); !visible || err != nil {
		t.Errorf("before the loss, carol sees PRIV = %v, %v, want true", visible, err)
	}
	d.RemovePerson(t, "PRIV", carol)
	if visible, err := sees(); visible || err != nil {
		t.Errorf("after the loss, carol sees PRIV = %v, %v, want false", visible, err)
	}

	d.Limit(t, carol)
	if kind, err := client.MemberKind(projectaccess.Fresh(t.Context()), carol); kind != projectaccess.MemberRestricted || err != nil {
		t.Errorf("carol's kind once she is limited = %q, %v, want %q", kind, err, projectaccess.MemberRestricted)
	}
	d.StopRoutes(t)
	if _, err := sees(); !projectaccess.Unanswered(err) {
		t.Errorf("an answer of stopped routes: %v, want none", err)
	}
	d.StartRoutes(t)
	if _, err := sees(); err != nil {
		t.Errorf("an answer once the routes are back: %v", err)
	}
}

func TestOneBrokerAtATimeGetsTheNotes(t *testing.T) {
	t.Parallel()
	d := New(t)
	d.AddPeople(t, olga, carol, dave)
	d.AddProject(t, "PRIV", olga)
	d.AddPerson(t, "PRIV", carol)
	broker := func() (url string, told chan cipherwire.AccessLoss) {
		told = make(chan cipherwire.AccessLoss, 10)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body cipherwire.AccessLosses
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("read the losses: %v", err)
			}
			for _, loss := range body.Losses {
				told <- loss
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(server.Close)
		return server.URL, told
	}
	want := func(told chan cipherwire.AccessLoss, person, project string, limited bool, again string) {
		t.Helper()
		got := testwait.Receive(t, "a loss", told)
		if got.ID == again {
			got = testwait.Receive(t, "a loss after the repeated one", told)
		}
		if got.Person != person || got.Project != project || got.Limited != limited {
			t.Errorf("the broker is told of %+v, want person %q, project %q, limited %v", got, person, project, limited)
		}
	}
	firstURL, first := broker()
	secondURL, second := broker()
	account := tokenFile(t, "the sender's token")

	d.MakePrivate(t, "PRIV")
	d.SendTo(t, firstURL, account)
	want(first, "", "PRIV", false, "")
	at := d.SetOwner(t, "PRIV", dave)
	lost := testwait.Receive(t, "the owner's loss", first)
	if lost.Person != olga || lost.RecordedAt.After(at) {
		t.Errorf("the broker is told of %+v, want olga's loss, recorded at the latest at %v", lost, at)
	}

	d.StopSending(t)
	d.Limit(t, carol)
	d.SendTo(t, secondURL, account)
	want(second, carol, "", true, lost.ID)
	d.StopSending(t)
	if len(first)+len(second) > 0 {
		t.Errorf("%d more losses came to the first broker and %d to the second, want none", len(first), len(second))
	}
}

// watched is a test whose failure another test reads.
type watched struct {
	testing.TB
	cleanups []func()
	failure  string
}

func (w *watched) Cleanup(clean func()) { w.cleanups = append(w.cleanups, clean) }

func (w *watched) Fatalf(format string, args ...any) {
	w.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (w *watched) end() {
	for _, clean := range slices.Backward(w.cleanups) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			clean()
		}()
		<-done
	}
}

// A test that wants Dispatch silent must not pass because Dispatch is gone.
func TestAProgramThatEndsBeforeItsTestFailsTheTest(t *testing.T) {
	t.Parallel()
	silent := &watched{TB: t}
	d := New(silent)
	d.StopRoutes(silent)
	if err := d.process.Kill(); err != nil {
		t.Fatalf("kill the program: %v", err)
	}
	silent.end()
	if !strings.Contains(silent.failure, "signal: killed") {
		t.Errorf("the test whose program was killed fails with %q, want the signal named", silent.failure)
	}
}
