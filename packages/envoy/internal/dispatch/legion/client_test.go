package legion

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var capSizedReads sync.Mutex

func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.http.Timeout = timeout }
}

func stateServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != StatePath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

type stuffing struct{}

func (stuffing) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

func paddedState(size int) io.Reader {
	const head = `{"daemon":{"project":"INFRA"},"issues":{"INFRA-1":{"key":"INFRA-1","phase":"implementing","pad":"`
	const tail = `"}}}`
	return io.MultiReader(strings.NewReader(head), io.LimitReader(stuffing{}, int64(size-len(head)-len(tail))), strings.NewReader(tail))
}

func streamedState(t *testing.T, size int, declared bool) (server *httptest.Server, written <-chan int64) {
	t.Helper()
	wrote := make(chan int64, 1)
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != StatePath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if declared {
			w.Header().Set("Content-Length", strconv.Itoa(size))
		}
		sent, _ := io.Copy(w, paddedState(size))
		select {
		case wrote <- sent:
		default:
		}
	}))
	t.Cleanup(server.Close)
	return server, wrote
}

func TestTheStateReadAsksForTheObservedView(t *testing.T) {
	t.Parallel()
	asked := make(chan *http.Request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r
		_, _ = w.Write([]byte(`{"issues":{}}`))
	}))
	defer server.Close()

	if _, _, err := New(server.URL).State(t.Context()); err != nil {
		t.Fatalf("read the state: %v", err)
	}
	request := <-asked
	if request.URL.Path != StatePath {
		t.Errorf("the read asked for %s, want %s", request.URL.Path, StatePath)
	}
	if query := request.URL.Query(); len(query) != 1 || !slices.Equal(query["view"], []string{"observed"}) {
		t.Errorf("the read's query is %v, want view=observed alone", query)
	}
}

func TestAStateOverTheOldCapIsReadWhole(t *testing.T) {
	t.Parallel()
	const size = 9 << 20
	server, _ := streamedState(t, size, false)

	state, bytes, err := New(server.URL).State(t.Context())
	if err != nil {
		t.Fatalf("a read of a %d-byte state: %v", size, err)
	}
	if bytes != size {
		t.Errorf("bytes = %d, want the %d the daemon sent", bytes, size)
	}
	observed := slices.ContainsFunc(state.Observations(), func(o Observation) bool {
		return o.IssueKey == "INFRA-1" && o.Field == FieldPhase && JSONString(o.Value) == PhaseImplementing
	})
	if !observed {
		t.Errorf("observations = %v, want INFRA-1's phase %q", state.Observations(), PhaseImplementing)
	}
}

func TestTheStateReadIsBoundedByTheRequestTimeout(t *testing.T) {
	t.Parallel()
	if RequestTimeout != 60*time.Second {
		t.Fatalf("RequestTimeout = %s, want the daemon's own 60s bound on the read", RequestTimeout)
	}
	if window := New("http://daemon.internal.example").http.Timeout; window != RequestTimeout {
		t.Fatalf("New gives a client a %s window, want RequestTimeout (%s)", window, RequestTimeout)
	}
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer silent.Close()

	client := New(silent.URL, WithTimeout(150*time.Millisecond))

	started := time.Now()
	_, bytes, err := client.State(t.Context())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a read of a daemon that never answers: err = %v, want one wrapping ErrUnavailable", err)
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Fatalf("the read waited %s, want the client's own window", waited)
	}
	if bytes != 0 {
		t.Errorf("bytes = %d, want none: nothing was read", bytes)
	}
}

func stateOfSize(size int) string {
	const head, tail = `{"issues":{},"pad":"`, `"}`
	return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
}

func TestABodyOverTheCapIsAFailedRead(t *testing.T) {
	t.Parallel()
	capSizedReads.Lock()
	defer capSizedReads.Unlock()
	if ResponseLimit != 64<<20 {
		t.Fatalf("ResponseLimit = %d, want 64 MiB (%d)", ResponseLimit, 64<<20)
	}
	stopped := fmt.Sprintf("the answer is over the %d-byte cap: it declares no Content-Length, and the read stopped at %d bytes",
		ResponseLimit, ResponseLimit+1)
	for _, over := range []struct {
		name      string
		size      int
		declared  bool
		failure   string
		bytes     int64
		sentBelow int64
	}{
		{"one byte over the cap, chunked", ResponseLimit + 1, false, stopped, ResponseLimit + 1, 0},
		{"with its Content-Length", 70_000_000, true, "the answer of 70000000 bytes is over the 67108864-byte cap", 70_000_000, ResponseLimit},
		{"chunked", 70_000_000, false, stopped, ResponseLimit + 1, 0},
		{"chunked and without end", 1 << 40, false, stopped, ResponseLimit + 1, 2 * ResponseLimit},
	} {
		t.Run(over.name, func(t *testing.T) {
			t.Parallel()
			if !over.declared {
				capSizedReads.Lock()
				defer capSizedReads.Unlock()
			}
			server, written := streamedState(t, over.size, over.declared)

			_, bytes, err := New(server.URL).State(t.Context())
			if !errors.Is(err, ErrResponseTooLarge) || !errors.Is(err, ErrUnavailable) {
				t.Fatalf("a read of a body over the cap: err = %v, want one wrapping both ErrResponseTooLarge and ErrUnavailable", err)
			}
			if !strings.Contains(err.Error(), over.failure) {
				t.Errorf("the failure reads %q, want it to name the cap and what the read knows of the size: %q", err, over.failure)
			}
			if int64(bytes) != over.bytes {
				t.Errorf("bytes = %d, want %d", bytes, over.bytes)
			}
			if over.sentBelow == 0 {
				return
			}
			if sent := testwait.Receive(t, "the daemon to stop writing after the read ended and the client hung up", written); sent >= over.sentBelow {
				t.Errorf("the daemon wrote %d bytes before the client hung up, want fewer than %d: the read stops at the cap", sent, over.sentBelow)
			}
		})
	}

	over := stateServer(t, stateOfSize(ResponseLimit+1))

	_, bytes, err := New(over.URL).State(t.Context())
	if !errors.Is(err, ErrResponseTooLarge) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a read of a body over the cap: err = %v, want one wrapping both ErrResponseTooLarge and ErrUnavailable", err)
	}
	if !strings.Contains(err.Error(), "67108864-byte cap") {
		t.Errorf("the refusal = %q, want it to name the 67108864-byte cap", err)
	}
	if bytes != ResponseLimit+1 {
		t.Errorf("bytes = %d, want the point the read stopped (%d)", bytes, ResponseLimit+1)
	}

	atTheCap, _ := streamedState(t, ResponseLimit, false)
	state, bytes, err := New(atTheCap.URL).State(t.Context())
	if err != nil {
		t.Fatalf("a read of a body exactly at the cap: %v", err)
	}
	if bytes != ResponseLimit {
		t.Errorf("bytes = %d, want the cap (%d)", bytes, ResponseLimit)
	}
	if phase := state.Issues["INFRA-1"].Phase; phase != PhaseImplementing {
		t.Errorf("INFRA-1's phase = %q, want %q", phase, PhaseImplementing)
	}
}

func TestABodyCutShortPastTheCapStopsAtTheCap(t *testing.T) {
	t.Parallel()
	capSizedReads.Lock()
	defer capSizedReads.Unlock()
	const sent = ResponseLimit + 1<<20
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.Copy(w, io.LimitReader(paddedState(2*sent), sent))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()

	_, bytes, err := New(server.URL).State(t.Context())
	if !errors.Is(err, ErrResponseTooLarge) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a read of a body cut short past the cap: err = %v, want one wrapping both ErrResponseTooLarge and ErrUnavailable", err)
	}
	if want := fmt.Sprintf("the answer is over the %d-byte cap: it declares no Content-Length, and the read stopped at %d bytes",
		ResponseLimit, ResponseLimit+1); !strings.Contains(err.Error(), want) {
		t.Errorf("the failure reads %q, want %q", err, want)
	}
	if bytes != ResponseLimit+1 {
		t.Errorf("bytes = %d, want the %d the read stopped at", bytes, ResponseLimit+1)
	}
}

func TestANineMiBStateIsReadWhole(t *testing.T) {
	t.Parallel()
	server := stateServer(t, stateOfSize(9<<20))
	state, bytes, err := New(server.URL).State(t.Context())
	if err != nil {
		t.Fatalf("a read of a 9 MiB state: %v, want it read whole", err)
	}
	if bytes != 9<<20 {
		t.Errorf("bytes = %d, want the whole body (%d)", bytes, 9<<20)
	}
	if state.Issues == nil {
		t.Errorf("the 9 MiB state parsed to no issues map, want the empty map it sent")
	}
}

const newFieldsState = `{
  "daemon": {"project": "INFRA", "contract": 47, "schema": 212},
  "admission": {
    "cap": 4,
    "active": ["INFRA-1", "INFRA-2"],
    "waiting": ["INFRA-3"],
    "trees": ["INFRA-1"],
    "rank": ` + readAdmissionRank + `,
    "blocked": [{"issue": "INFRA-1", "waitingOn": ["INFRA-2"], "kind": "children"}]
  },
  "issues": {
    "INFRA-1": {
      "key": "INFRA-1", "generation": 3, "phase": "implementing", "status": "doing",
      "tree": "INFRA-1",
      "slot": {"index": 0, "admittedAt": "2026-11-03T10:00:00Z"},
      "architect": {"session": "s-1", "state": "working", "pluginContract": 47},
      "workers": {"implementer": {"claim": {"session": "s-2", "state": "working", "pluginContract": 47}, "rounds": 1}}
    },
    "INFRA-2": {
      "key": "INFRA-2", "generation": 1, "phase": "planning", "status": "doing",
      "tree": "INFRA-1",
      "slot": {"index": 1, "admittedAt": "2026-11-03T10:01:00Z"},
      "workers": {"planner": {"claim": {"session": "s-3", "state": "ready", "pluginContract": 47}, "rounds": 1}}
    }
  },
  "pendingStatusWrites": [], "heldOutboxRows": [], "strandedClaims": [],
  "capabilities": [], "consumers": [], "repositories": {"owners": [], "mapped": []},
  "settings": {"concurrency": 4}
}`

func TestAStateWithTheNewAdmissionFieldsParses(t *testing.T) {
	t.Parallel()
	server := stateServer(t, newFieldsState)

	state, bytes, err := New(server.URL).State(t.Context())
	if err != nil {
		t.Fatalf("read a state carrying dispatch://INFRA-980's new fields: %v", err)
	}
	if int64(bytes) != int64(len(newFieldsState)) {
		t.Errorf("bytes = %d, want the %d the daemon sent", bytes, len(newFieldsState))
	}
	assertAdmissionRankJSON(t, encodeValue(state.Admission.Rank), json.RawMessage(readAdmissionRank))
	if len(state.Issues) != 2 {
		t.Fatalf("issues = %v, want both", state.Issues)
	}
	child := state.Issues["INFRA-2"]
	if child.Tree == nil || *child.Tree != "INFRA-1" {
		t.Errorf("INFRA-2's tree = %v, want the root INFRA-1 the new field names", child.Tree)
	}
	if child.Slot == nil || child.Slot.Index != 1 {
		t.Errorf("INFRA-2's slot = %v, want slot 1 read from the issue's own record", child.Slot)
	}
	if child.Workers["planner"].Claim.State != "ready" {
		t.Errorf("INFRA-2's planner = %v, want its claim state", child.Workers["planner"])
	}
}

func TestAStateFromTodaysDaemonParses(t *testing.T) {
	t.Parallel()
	const today = `{"daemon":{"project":"INFRA","contract":46},
	  "admission":{"cap":4,"active":["INFRA-1"],"waiting":[],"blocked":[]},
	  "issues":{"INFRA-1":{"key":"INFRA-1","phase":"reviewing","status":"doing",
	    "slot":{"index":0,"admittedAt":"2026-11-03T10:00:00Z"},
	    "workers":{"reviewer":{"claim":{"session":"s-9","state":"working"},"rounds":2}}}}}`
	server := stateServer(t, today)

	state, _, err := New(server.URL).State(t.Context())
	if err != nil {
		t.Fatalf("read today's state: %v", err)
	}
	issue := state.Issues["INFRA-1"]
	if issue.Tree != nil {
		t.Errorf("tree = %v, want none: this daemon sends no tree field", *issue.Tree)
	}
}

func TestTheStateReadStatesNoContractAndKeepsP0Holders(t *testing.T) {
	t.Parallel()
	const body = `{"admission":{"cap":2,"p0Holders":3,"active":["ACME-1","ACME-2","ACME-3","ACME-4","ACME-5"]},
	  "issues":{"ACME-1":{"key":"ACME-1","phase":"implementing","slot":{"index":0}}}}`
	asked := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- r.Header.Clone():
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	state, _, err := New(server.URL).State(t.Context())
	if err != nil {
		t.Fatalf("read a state carrying admission.p0Holders: %v", err)
	}
	var header http.Header
	select {
	case header = <-asked:
	default:
		t.Fatal("the daemon was asked nothing, so this test proves nothing")
	}
	if stated := header.Values("Legion-Plugin-Contract"); len(stated) != 0 {
		t.Errorf("the read states Legion-Plugin-Contract %v, want none: the daemon serves its own body, P0 holders included, to a caller in no pod that states none", stated)
	}
	if state.Admission == nil || state.Admission.P0Holders == nil || *state.Admission.P0Holders != 3 {
		t.Fatalf("the decoded admission = %+v, want the daemon's 3 P0 holders", state.Admission)
	}
	for _, observation := range state.Observations() {
		if observation.IssueKey != AdmissionKey || observation.Field != FieldAdmission {
			continue
		}
		if recorded := AdmissionOf(observation.Value); recorded == nil || recorded.P0Holders == nil || *recorded.P0Holders != 3 {
			t.Errorf("the read records the admission block %s, want the daemon's 3 P0 holders in it", observation.Value)
		}
		return
	}
	t.Fatal("the read records no admission block, so the board has no number to copy")
}

func TestAMalformedOrRefusedAnswerIsAFailedRead(t *testing.T) {
	t.Parallel()
	malformed := stateServer(t, `{"issues": {`)
	if _, bytes, err := New(malformed.URL).State(t.Context()); !errors.Is(err, ErrUnavailable) || bytes == 0 {
		t.Fatalf("a malformed body: err = %v bytes = %d, want a failed read of what it sent", err, bytes)
	}

	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer refusing.Close()
	_, _, err := New(refusing.URL).State(t.Context())
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "503") {
		t.Fatalf("a 503: err = %v, want a failed read naming the status", err)
	}
}

func TestAStateReadFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	elsewhere := stateServer(t, `{"issues":{"INFRA-1":{"key":"INFRA-1","phase":"implementing"}}}`)
	var followed int
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed++
		http.Redirect(w, r, elsewhere.URL+StatePath, http.StatusFound)
	}))
	defer redirecting.Close()

	state, _, err := New(redirecting.URL).State(t.Context())
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "302") {
		t.Fatalf("a read of a daemon that redirects: err = %v, want a failure naming the 302", err)
	}
	if len(state.Issues) != 0 {
		t.Errorf("the read answered %v, want nothing: the daemon it names did not answer it", state.Issues)
	}
	if followed != 1 {
		t.Errorf("the client made %d calls, want the one the setting's host answered", followed)
	}
}

func TestAFailedCallNamesNoAddress(t *testing.T) {
	t.Parallel()
	address := testport.Refused(t)

	_, _, err := New("http://" + address).State(t.Context())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a read of a daemon that is down: err = %v, want one wrapping ErrUnavailable", err)
	}
	if strings.Contains(err.Error(), address) {
		t.Errorf("the failure reads %q, want no daemon address in it", err)
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("the failure reads %q, want the transport's own reason", err)
	}
}
