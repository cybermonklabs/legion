//go:build headadds

package headadds

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener run's sessions and roles: a session a message is stored for, the holder of a role
// that is sent to, and the session that claims the kept role once its send was kept.
const (
	listenerSession    = "ses_headadds_session"
	listenerHolder     = "ses_headadds_holder"
	listenerKeptHolder = "ses_headadds_kept_holder"
	listenerSender     = "ses_headadds_sender"
	listenerHeldRole   = "headadds-held"
	listenerKeptRole   = "headadds-kept"
	listenerToken      = "headadds-listener-token"
)

// listenerRunAtLeast is how long each listener run holds the listener once its traffic has started,
// so the work it does on timers of its own (the absence producer's clock among it, which steps once
// at its start and every 18 s after) falls into each run alike.
const listenerRunAtLeast = 40 * time.Second

// relayPaused is the listener's line, at the base and at the head, for a relay that took a session
// for unreachable because it answered no frame within the receipt wait: the relay then probes it
// again, and the check fails such a run.
const relayPaused = "session relay paused: the session answered no frame within the receipt wait"

// keptSweepPasses is the listener's count of completed kept-lane sweep passes, at the base and at
// the head, served once the first pass completes.
const keptSweepPasses = "envoy_role_kept_sweep_passes_total"

func listenerProgram() program {
	return program{
		name: "listener", module: "packages/envoy", pkg: "./cmd/listener",
		sessions: []string{listenerSession, listenerHolder, listenerKeptHolder, listenerSender},
		provision: func(t *testing.T, r *run) {
			listenertest.Provision(t, r.uri, nil)
		},
		drive: driveListener,
		check: checkListener,
	}
}

// driveListener starts the listener on a loopback port the test holds and drives the run's
// traffic: a message stored for a session, a send to a role its holder confirms, a send to a role
// no session holds, which is kept, and its holder's claim, which the kept lane forwards, and the
// first session's clean stop. Every stand-in answers each frame done at once, well within the
// relay's receipt wait, and a run in which a relay paused fails.
func driveListener(t *testing.T, r *run, binary string) (*process, string) {
	t.Helper()
	held := cmdtest.HoldPort(t)
	url := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	cmd := exec.Command(binary)
	cmd.Env = r.env(
		"PORT="+strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID="+runMachine,
		"NATS_URLS="+r.proxy.URL(),
		"ENVOY_API_TOKEN="+listenerToken,
	)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	p := startProcess(t, "the listener", cmd)
	p.awaitHealthy(t, url+"/healthz", "healthy")
	started := time.Now()

	stands := map[string]*listenertest.StandIn{}
	for _, session := range []string{listenerSession, listenerHolder, listenerKeptHolder} {
		conn := testnats.Connect(t, r.uri)
		t.Cleanup(conn.Close)
		stands[session] = listenertest.StartStandIn(t, conn, session, listenertest.Done)
		listenerCall(t, url, http.MethodPost, "/v1/interests/subscribe", map[string]any{
			"session_id": session, "self_subscribed": true, "topics": []string{},
			"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		}, http.StatusOK)
	}

	item := envelope(contracts.LegacyAgentSubject(listenerSession), "a message for the session")
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish(item.Topic, data, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the session's message: %v", err)
	}
	awaitFrame(t, stands[listenerSession], "a message for the session")

	listenerCall(t, url, http.MethodPost, "/v1/roles/set", map[string]string{"session_id": listenerHolder, "role": listenerHeldRole}, http.StatusOK)
	listenerCall(t, url, http.MethodPost, "/v1/messages/publish", map[string]any{
		"topic": contracts.RoleTopicPrefix + listenerHeldRole, "message": "a send to a held role", "source": "agent", "source_session": listenerSender,
	}, http.StatusOK)
	awaitFrame(t, stands[listenerHolder], "a send to a held role")

	answer := listenerCall(t, url, http.MethodPost, "/v1/messages/publish", map[string]any{
		"topic": contracts.RoleTopicPrefix + listenerKeptRole, "message": "a send to a role no session holds", "source": "agent", "source_session": listenerSender,
	}, http.StatusAccepted)
	var kept struct {
		Kept bool `json:"kept"`
	}
	if err := json.Unmarshal([]byte(answer), &kept); err != nil || !kept.Kept {
		t.Fatalf("the send to a role no session holds was not kept: %s (%v)", answer, err)
	}
	listenerCall(t, url, http.MethodPost, "/v1/roles/set", map[string]string{"session_id": listenerKeptHolder, "role": listenerKeptRole}, http.StatusOK)
	awaitFrame(t, stands[listenerKeptHolder], "a send to a role no session holds")

	listenerCall(t, url, http.MethodDelete, "/v1/sessions/"+listenerSession, nil, http.StatusOK)

	p.holdUntil(t, started.Add(listenerRunAtLeast))
	// The kept-lane sweep passes at a fixed phase of a five-minute interval of the wall clock, so
	// a run as long as the others may hold one pass or none: each run waits for its first, which
	// serves its counters and sends its reads, so every run holds the same work of it.
	testwait.Until(t, "the listener's first kept-lane sweep pass", func() (string, bool) {
		p.running(t)
		names, _ := seriesNames(t, url+"/metrics")
		return fmt.Sprint(names), slices.Contains(names, keptSweepPasses)
	})
	if strings.Contains(p.stderr.String()+p.stdout.String(), relayPaused) {
		t.Fatalf("%s: a relay paused, so the run's requests hold its probe", r.kind.label)
	}
	for session, stand := range stands {
		if stand.Probes() != 0 {
			t.Fatalf("%s: %s's stand-in received %d connection probes, which this traffic sends none of", r.kind.label, session, stand.Probes())
		}
	}
	return p, url + "/metrics"
}

// checkListener holds the listener's runs to what the check asks of it alone: the base with the
// census on writes the producer's records, and the head, given the same setting, starts, and no
// absence producer runs there or writes anything.
func checkListener(t *testing.T, first, _, head observation) {
	t.Helper()
	if len(first.censusKeys) == 0 {
		t.Errorf("listener: the base with the census on wrote no key under %s, so this run cannot tell a producer that writes from one that does not", censusKeyPrefix)
	}
	if len(head.censusKeys) != 0 {
		t.Errorf("listener: the head, with %s, wrote the absence producer's records %q", censusSetting, head.censusKeys)
	}
	if !slices.ContainsFunc(first.series, absenceSeries) {
		t.Errorf("listener: the base with the census on serves no envoy_absence_census_ series, so this run cannot tell the producer's series apart")
	}
}

// envelope is a message on topic carrying text, as a session's message is stored.
func envelope(topic, text string) contracts.Envelope {
	eventID := "evt-" + id.New()
	return contracts.Envelope{
		EventID: eventID, Source: "agent", SourceEventID: eventID, Topic: topic, DedupeKey: "headadds." + eventID,
		IssuedAt: contracts.NowMillis(), PayloadSummary: text, Payload: text, TraceID: "trace-" + eventID,
	}
}

// awaitFrame waits for stand to receive a frame that carries text.
func awaitFrame(t *testing.T, stand *listenertest.StandIn, text string) {
	t.Helper()
	for {
		frame := stand.Next(t)
		if bytes.Contains(frame.Msg.Data, []byte(text)) {
			return
		}
	}
}

// listenerCall makes one call of the listener's /v1 under the shared token and fails the test
// unless it answers want; it answers the body.
func listenerCall(t *testing.T, base, method, path string, body any, want int) string {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, base+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerToken)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != want {
		t.Fatalf("%s %s answered %d %s, want %d", method, path, response.StatusCode, answer, want)
	}
	return string(answer)
}
