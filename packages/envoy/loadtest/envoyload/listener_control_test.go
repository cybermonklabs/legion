package envoyload

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// capturedAnswer is one captured answer of a control call, as `curl -sS -i` wrote it: its status,
// its content type and its body.
type capturedAnswer struct {
	status      int
	contentType string
	body        []byte
}

// readCapturedAnswer reads the captured answer rel.
func readCapturedAnswer(t *testing.T, rel string) capturedAnswer {
	t.Helper()
	head, body, ok := bytes.Cut(capturedFixture(t, rel), []byte("\r\n\r\n"))
	if !ok {
		t.Fatalf("the captured answer %s has no end of its head", rel)
	}
	lines := strings.Split(string(head), "\r\n")
	fields := strings.Fields(lines[0])
	if len(fields) < 2 {
		t.Fatalf("the captured answer %s has no status line: %q", rel, lines[0])
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("the captured answer %s: %v", rel, err)
	}
	answer := capturedAnswer{status: status, body: body}
	for _, line := range lines[1:] {
		if name, value, ok := strings.Cut(line, ": "); ok && strings.EqualFold(name, "Content-Type") {
			answer.contentType = value
		}
	}
	return answer
}

// replayedCall is one call the capture made of a control: its request, the body it sent, "" for
// none, and the captured answer it got.
type replayedCall struct {
	request string
	body    string
	answer  string
}

// replayControl is a control server that answers each call the capture made, in the order the
// capture made them, with the listener's captured answer, and fails the test on any other request
// or on a body other than the capture's. It answers its address.
func replayControl(t *testing.T, calls ...replayedCall) string {
	t.Helper()
	var mu sync.Mutex
	queued := map[string][]replayedCall{}
	for _, call := range calls {
		queued[call.request] = append(queued[call.request], call)
	}
	answers := map[string]capturedAnswer{}
	for _, call := range calls {
		answers[call.answer] = readCapturedAnswer(t, call.answer)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := r.Method + " " + r.URL.RequestURI()
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		next := queued[request]
		if len(next) > 0 {
			queued[request] = next[1:]
		}
		mu.Unlock()
		if len(next) == 0 {
			t.Errorf("the control took %s, which the capture made no more", request)
			http.Error(w, "not captured", http.StatusTeapot)
			return
		}
		if string(body) != next[0].body {
			t.Errorf("%s sent %s, the capture %s", request, body, next[0].body)
		}
		answer := answers[next[0].answer]
		if answer.contentType != "" {
			w.Header().Set("Content-Type", answer.contentType)
		}
		w.WriteHeader(answer.status)
		_, _ = w.Write(answer.body)
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

// capturedControls is the control client of the captured listeners: each one's log, read from
// the capture, whose control address the capture's calls went to, which the test's replaying
// control at replays stands in for.
func capturedControls(t *testing.T, logs map[string]ListenerLog, replays map[string]string) *listenerControls {
	t.Helper()
	return &listenerControls{log: func(_ context.Context, instance string) (ListenerLog, error) {
		log, ok := logs[instance]
		if !ok {
			t.Fatalf("no captured log of %s", instance)
		}
		if log.ControlAddr != "" {
			log.ControlAddr = replays[instance]
		}
		return log, nil
	}}
}

// The client of the listener's observation control reads each answer the head capture holds: for
// registration-before-confirm the arm, the report with its session and the release, and the
// control's own refusal of a release again; for census-before-fetch on three listeners the arm on
// each, the holder's report, with its machine id and process id from its log, the reach of a
// listener that holds no count, which is no report, and the release; for relay-before-first-start
// the exact acknowledgement of the armed set, the engaged report and the discarded state, each
// with the process id its log's records carry; and for a normal build, which refuses the control's
// setting at its start and answers each /test/ route 404, no control.
func TestTheListenerControlClientReadsEachCapturedAnswer(t *testing.T) {
	t.Parallel()
	const control = headCapture + "/listener-control"
	const plant = headCapture + "/binding-never-relayed"
	logs := map[string]ListenerLog{
		"c0a": capturedListenerLog(t, headCapture+"/processes/c0a"),
		"m0a": capturedListenerLog(t, headCapture+"/processes/m0a"),
		"m2a": capturedListenerLog(t, headCapture+"/processes/m2a"),
		"n0a": capturedListenerLog(t, headCapture+"/processes/n0a"),
		"n0x": capturedListenerLog(t, control+"/processes/n0x"),
		"m3a": capturedListenerLog(t, plant+"/processes/m3a"),
		"m3b": capturedListenerLog(t, plant+"/processes/m3b"),
		"m5a": capturedListenerLog(t, plant+"/processes/m5a"),
	}
	t.Run("each tagged listener's log names the control address the capture called", func(t *testing.T) {
		t.Parallel()
		for instance, addr := range map[string]string{"c0a": "127.0.0.1:38747", "m0a": "127.0.0.1:43489", "m2a": "127.0.0.1:39831",
			"m3a": "127.0.0.1:35899", "m3b": "127.0.0.1:37187", "m5a": "127.0.0.1:34257"} {
			if got := logs[instance].ControlAddr; got != addr {
				t.Errorf("the log of %s names the control %q, want %q", instance, got, addr)
			}
		}
	})
	t.Run("registration-before-confirm: the arm, the report with its session, the release", func(t *testing.T) {
		t.Parallel()
		const dir = control + "/registration-before-confirm"
		controls := capturedControls(t, logs, map[string]string{"c0a": replayControl(t,
			replayedCall{"POST /test/holds", `{"barrier":"registration-before-confirm","session_id":"cap-confirm-1"}`, dir + "/arm.http"},
			replayedCall{"GET /test/events?after=0", "", dir + "/report-events.http"},
			replayedCall{"POST /test/holds/h1/release", "", dir + "/release.http"},
			replayedCall{"POST /test/holds/h1/release", "", dir + "/release-again.http"},
		)})
		ctx := testwait.Context(t)
		hold, err := controls.Arm(ctx, "c0a", listenertest.BarrierRegistrationBeforeConfirm, listenertest.Selector{SessionID: "cap-confirm-1"})
		if err != nil || hold.ID != "h1" || hold.Barrier != listenertest.BarrierRegistrationBeforeConfirm || hold.Selector.SessionID != "cap-confirm-1" || len(hold.Reached) != 0 {
			t.Fatalf("the arm reads %+v, %v", hold, err)
		}
		events, err := controls.Events(ctx, "c0a", 0)
		if err != nil {
			t.Fatal(err)
		}
		reached := slices.IndexFunc(events, func(e listenertest.Event) bool {
			return e.Kind == listenertest.EventReached && e.Hold == hold.ID && e.Barrier == hold.Barrier && e.SessionID == "cap-confirm-1"
		})
		if reached < 0 {
			t.Fatalf("the report names no reach of %s for cap-confirm-1 among %d events", hold.ID, len(events))
		}
		if err := controls.Release(ctx, "c0a", hold.ID); err != nil {
			t.Fatalf("the release reads %v", err)
		}
		err = controls.Release(ctx, "c0a", hold.ID)
		var refused *listenertest.ControlError
		if !errors.As(err, &refused) || refused.Status != http.StatusNotFound || errors.Is(err, listenertest.ErrNoControl) || !strings.Contains(err.Error(), "no such hold is armed: h1") {
			t.Errorf("a release of a hold no longer armed reads %v, want the control's own 404, which is a control", err)
		}
	})
	t.Run("census-before-fetch: the arm on each listener, the holder's report, a listener's reach that holds no count, the release", func(t *testing.T) {
		t.Parallel()
		const dir = control + "/census-before-fetch"
		holds := map[string]string{"c0a": "h2", "m0a": "h1", "m2a": "h1"}
		replays := map[string]string{}
		for instance, id := range holds {
			replays[instance] = replayControl(t,
				replayedCall{"POST /test/holds", `{"barrier":"census-before-fetch"}`, dir + "/" + instance + "/arm.http"},
				replayedCall{"GET /test/events?after=0", "", dir + "/" + instance + "/events.http"},
				replayedCall{"POST /test/holds/" + id + "/release", "", dir + "/" + instance + "/release.http"},
			)
		}
		controls := capturedControls(t, logs, replays)
		ctx := testwait.Context(t)
		var reports []string
		for _, instance := range []string{"m0a", "c0a", "m2a"} {
			hold, err := controls.Arm(ctx, instance, listenertest.BarrierCensusBeforeFetch, listenertest.Selector{})
			if err != nil || hold.ID != holds[instance] || hold.Barrier != listenertest.BarrierCensusBeforeFetch || hold.Selector != (listenertest.Selector{}) {
				t.Fatalf("the arm at %s reads %+v, %v", instance, hold, err)
			}
			events, err := controls.Events(ctx, instance, 0)
			if err != nil {
				t.Fatal(err)
			}
			reach := slices.IndexFunc(events, func(e listenertest.Event) bool { return e.Kind == listenertest.EventReached && e.Hold == hold.ID })
			if reach < 0 {
				t.Fatalf("%s reports no reach of its hold %s", instance, hold.ID)
			}
			if censusHolderReach(events[reach], hold.ID) {
				log := logs[instance]
				reports = append(reports, instance+" "+log.MachineID+" "+log.ProcessID+" "+events[reach].Census.Nonce)
			}
			if err := controls.Release(ctx, instance, hold.ID); err != nil {
				t.Fatalf("the release at %s reads %v", instance, err)
			}
		}
		if want := []string{"c0a ctl-0 bd1d827be05ab0fef57d889f9f930541 WGAHGWSIXZZXDN5IOZKRNQTNXC"}; !slices.Equal(reports, want) {
			t.Errorf("the holder's reports are %q, want %q: m0a and m2a reach the barrier holding no count, which is no report", reports, want)
		}
	})
	t.Run("relay-before-first-start: the armed set's acknowledgement, the engaged report, the discarded state", func(t *testing.T) {
		t.Parallel()
		planted := []string{"cap-planted-62e3d186f207", "cap-planted-888c5730c18d", "cap-planted-72446ad23888"}
		armed := `{"session_ids":["cap-planted-62e3d186f207","cap-planted-888c5730c18d","cap-planted-72446ad23888"]}`
		const gate = "/test/gates/relay-before-first-start"
		replays := map[string]string{
			"m3a": replayControl(t, replayedCall{"POST " + gate, armed, plant + "/u2-arm-m3a.http"}, replayedCall{"GET " + gate, "", plant + "/u3-report-m3a.http"}),
			"m5a": replayControl(t, replayedCall{"POST " + gate, armed, plant + "/u2-arm-m5a.http"}, replayedCall{"GET " + gate, "", plant + "/u8-report-m5a-after-discard.http"},
				replayedCall{"POST " + gate + "/discard", "", plant + "/u8-discard-m5a.http"}),
			"m3b": replayControl(t, replayedCall{"GET " + gate, "", plant + "/u3-replacement-gate.http"}),
		}
		controls := capturedControls(t, logs, replays)
		ctx := testwait.Context(t)
		sorted := slices.Sorted(slices.Values(planted))
		for _, instance := range []string{"m3a", "m5a"} {
			ack, err := controls.ArmStartHolds(ctx, instance, planted)
			if err != nil || ack.Gate != listenertest.GateRelayBeforeFirstStart || ack.Instance != instance || ack.ProcessID != logs[instance].ProcessID ||
				!slices.Equal(ack.SessionIDs, sorted) || ack.Count != len(planted) {
				t.Errorf("the arm at %s reads %+v, %v; want the planted set sorted, its count and the process id %s of its log", instance, ack, err, logs[instance].ProcessID)
			}
		}
		report, err := controls.StartHolds(ctx, "m3a")
		if err != nil || report.Instance != "m3a" || report.ProcessID != logs["m3a"].ProcessID || len(report.Holds) != len(planted) {
			t.Fatalf("the old holder's report reads %+v, %v", report, err)
		}
		for _, id := range planted {
			if hold, ok := report.Hold(id); !ok || !hold.Engaged || hold.FirstAttempt == nil || hold.Attempts != 1 || hold.Discarded {
				t.Errorf("the old holder reports %s as %+v, want engaged once and not discarded", id, hold)
			}
		}
		discarded, err := listenertest.NewControlClient(replays["m5a"]).DiscardStartHoldsContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		after, err := controls.StartHolds(ctx, "m5a")
		if err != nil || !jsonEqual(t, after, discarded) || after.ProcessID != logs["m5a"].ProcessID {
			t.Fatalf("the report after the discard reads %+v, %v; the discard %+v", after, err, discarded)
		}
		for _, hold := range after.Holds {
			if !hold.Discarded || hold.Engaged || !slices.Contains(planted, hold.SessionID) {
				t.Errorf("the discarded set holds %+v, want each planted session discarded and never engaged", hold)
			}
		}
		replacement, err := controls.StartHolds(ctx, "m3b")
		if err != nil || replacement.Instance != "m3b" || replacement.ProcessID != logs["m3b"].ProcessID || len(replacement.Holds) != 0 {
			t.Errorf("the unarmed replacement's report reads %+v, %v", replacement, err)
		}
	})
	t.Run("a normal build is no control", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		for _, normal := range []string{"n0x", "n0a"} {
			if logs[normal].ControlAddr != "" {
				t.Fatalf("the normal build %s names a control at %s", normal, logs[normal].ControlAddr)
			}
			controls := capturedControls(t, logs, nil)
			if _, err := controls.ArmStartHolds(ctx, normal, []string{"cap-planted-62e3d186f207"}); !errors.Is(err, listenertest.ErrNoControl) {
				t.Errorf("an arm at the normal build %s reads %v, want no control", normal, err)
			}
		}
		if !strings.Contains(string(capturedFixture(t, control+"/processes/n0x/stderr")), "ENVOY_OBSERVATION_ADDR") {
			t.Error("the normal build n0x's output does not name the setting it refused")
		}
		addr := replayControl(t, replayedCall{"GET /test/holds", "", control + "/normal-build/test-holds.http"})
		if _, err := listenertest.NewControlClient(addr).HoldsContext(ctx); !errors.Is(err, listenertest.ErrNoControl) {
			t.Errorf("a normal build's 404 at /test/holds reads %v, want no control", err)
		}
	})
}
