package envoy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/testcheckout"
)

const clientExchanges = "packages/envoy/cmd/listener/testdata/client-exchanges"

type clientExchange struct {
	Request    string          `json:"request"`
	Sent       any             `json:"sent"`
	Status     int             `json:"status"`
	RetryAfter string          `json:"retry_after"`
	Answer     json.RawMessage `json:"answer"`
}

// recordedListener returns a client of a stand-in that takes only the requests of the file, in its order, and gives
// each the answer that the listener gave it in cmd/listener's test of this name.
func recordedListener(t *testing.T, file string) *Client {
	t.Helper()
	var exchanges []clientExchange
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), clientExchanges, file))
	if err == nil {
		err = json.Unmarshal(data, &exchanges)
	}
	if err != nil || len(exchanges) == 0 {
		t.Fatalf("read the listener's exchanges %s/%s: %d, %v", clientExchanges, file, len(exchanges), err)
	}
	next := make(chan clientExchange, len(exchanges))
	for _, exchange := range exchanges {
		next <- exchange
	}
	close(next)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchange, ok := <-next
		var sent any
		if r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Errorf("decode the body of %s %s: %v", r.Method, r.RequestURI, err)
			}
		}
		if asked := r.Method + " " + r.RequestURI; !ok || asked != exchange.Request || !reflect.DeepEqual(sent, exchange.Sent) {
			t.Errorf("Dispatch's client asked %s with %v, and the next request in %s is %q with %v", asked, sent, file, exchange.Request, exchange.Sent)
			http.Error(w, "no recorded answer", http.StatusNotImplemented)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if exchange.RetryAfter != "" {
			w.Header().Set("Retry-After", exchange.RetryAfter)
		}
		w.WriteHeader(exchange.Status)
		_, _ = w.Write(exchange.Answer)
	}))
	t.Cleanup(func() {
		listener.Close()
		if !t.Failed() && len(next) != 0 {
			t.Errorf("Dispatch's client made no request for the last %d exchanges of %s", len(next), file)
		}
	})
	return New(listener.URL, WithClock(clocktest.Held()))
}

func TestTheListenersClientsReadItsRoleAndSessionAnswers(t *testing.T) {
	t.Parallel()
	dispatch := recordedListener(t, "roles-and-sessions.json")

	if rows, err := dispatch.Sessions(t.Context()); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("Dispatch's sessions of a listener that holds none = %+v, %v, want an empty list", rows, err)
	}

	for _, row := range []struct{ name, role, holder, state string }{
		{"a live holder", "live-role", "ses_live", StateLive},
		{"a lapsed holder that is gone", "gone-role", "", ""},
		{"a lapsed holder that is unresponsive", "stalled-role", "ses_stalled", StateUnresponsive},
		{"a lapsed holder whose liveness renewal reserves the role", "reserved-role", "", ""},
		{"no claim on the role", "unheld-role", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := dispatch.Role(t.Context(), row.role)
			if row.holder == "" {
				if !errors.Is(err, ErrNoRoleHolder) || errors.Is(err, ErrUnavailable) {
					t.Errorf("Dispatch's Role = %+v, %v, want ErrNoRoleHolder alone", holder, err)
				}
			} else if err != nil || holder.SessionID != row.holder || holder.State != row.state {
				t.Errorf("Dispatch's Role = %+v, %v, want %s, %s", holder, err, row.holder, row.state)
			}
		})
	}

	t.Run("one live and one unresponsive session", func(t *testing.T) {
		want := []string{"ses_live live", "ses_stalled unresponsive"}
		rows, err := dispatch.Sessions(t.Context())
		if got := sessionStates(rows); err != nil || !slices.Equal(got, want) {
			t.Errorf("Dispatch: %q, %v, want %q", got, err, want)
		}
		rows, err = dispatch.SessionsByID(t.Context(), []string{"ses_gone", "ses_live", "ses_stalled"})
		if got := sessionStates(rows); err != nil || !slices.Equal(got, want) {
			t.Errorf("Dispatch, asked by id: %q, %v, want %q", got, err, want)
		}
	})
}

func sessionStates(rows []Session) []string {
	states := make([]string, len(rows))
	for i, row := range rows {
		states[i] = row.SessionID + " " + row.State
	}
	slices.Sort(states)
	return states
}

func TestTheListenersClientsReadItsRefillingLists(t *testing.T) {
	t.Parallel()
	_, err := recordedListener(t, "refilling-lists.json").Sessions(t.Context())
	var refilling *RefillingError
	if !errors.As(err, &refilling) || refilling.RetryAfter != "5" {
		t.Errorf("Dispatch's Sessions = %v, want a *RefillingError with Retry-After 5", err)
	}
}

func TestTheListenersClientsReadASubscriptionAndItsRemovals(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.contract"
	dispatch := recordedListener(t, "subscription-and-removals.json")
	followers := func(want ...string) {
		t.Helper()
		rows, err := dispatch.ListInterests(t.Context(), topic)
		got := make([]string, len(rows))
		for i, row := range rows {
			got[i] = row.SessionID
		}
		if err != nil || rows == nil || !slices.Equal(got, want) {
			t.Errorf("Dispatch's ListInterests of %s = %+v, %v, want %q", topic, rows, err, want)
		}
	}

	followers("ses_follower")
	for _, removal := range []string{"first", "second"} {
		if removed, err := dispatch.Unsubscribe(t.Context(), "ses_follower", []string{topic}, Asker{}); err != nil || !slices.Equal(removed, []string{topic}) {
			t.Errorf("the %s removal = %q, %v, want %q", removal, removed, err, topic)
		}
		followers()
	}
	if removed, err := dispatch.Unsubscribe(t.Context(), "ses_unknown", []string{topic}, Asker{}); err != nil || len(removed) != 0 {
		t.Errorf("the removal for a session with no record = %q, %v, want none", removed, err)
	}
}
