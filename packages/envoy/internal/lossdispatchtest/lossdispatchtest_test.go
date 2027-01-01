package lossdispatchtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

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

// The broker's own client asks, so the routes, the held answer and the stop are what the broker meets.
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

	held := d.HoldAnswer(carol, "PRIV")
	old := make(chan bool, 1)
	go func() {
		visible, err := sees()
		if err != nil {
			t.Errorf("the held answer: %v", err)
		}
		old <- visible
	}()
	held.AwaitJudged(t)
	d.RemovePerson(t, "PRIV", carol)
	if visible, err := sees(); visible || err != nil {
		t.Errorf("after the loss, carol sees PRIV = %v, %v, want false", visible, err)
	}
	held.Release()
	if !testwait.Receive(t, "the held answer", old) {
		t.Error("the answer that was judged before the loss says that carol does not see PRIV")
	}

	d.Limit(t, carol)
	if kind, err := client.MemberKind(projectaccess.Fresh(t.Context()), carol); kind != projectaccess.MemberRestricted || err != nil {
		t.Errorf("carol's kind once she is limited = %q, %v, want %q", kind, err, projectaccess.MemberRestricted)
	}
	d.StopRoutes()
	if _, err := sees(); !projectaccess.Unanswered(err) {
		t.Errorf("an answer of stopped routes: %v, want none", err)
	}
	d.StartRoutes()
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
	d.SendTo(firstURL, account)
	want(first, "", "PRIV", false, "")
	at := d.SetOwner(t, "PRIV", dave)
	lost := testwait.Receive(t, "the owner's loss", first)
	if lost.Person != olga || lost.RecordedAt.After(at) {
		t.Errorf("the broker is told of %+v, want olga's loss, recorded at the latest at %v", lost, at)
	}

	d.StopSending()
	d.Limit(t, carol)
	d.SendTo(secondURL, account)
	want(second, carol, "", true, lost.ID)
	d.StopSending()
	if len(first)+len(second) > 0 {
		t.Errorf("%d more losses came to the first broker and %d to the second, want none", len(first), len(second))
	}
}
