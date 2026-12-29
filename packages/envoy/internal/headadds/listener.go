package main

import (
	"bytes"
	"encoding/json"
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

const (
	listenerSession    = "ses_headadds_session"
	listenerHolder     = "ses_headadds_holder"
	listenerKeptHolder = "ses_headadds_kept_holder"
	listenerSender     = "ses_headadds_sender"
	listenerHeldRole   = "headadds-held"
	listenerKeptRole   = "headadds-kept"
	listenerToken      = "headadds-listener-token"
)

const listenerRunLength = 5*time.Minute + 20*time.Second

const relayPaused = "session relay paused: the session answered no frame within the receipt wait"

const keptSweepPasses = "envoy_role_kept_sweep_passes_total"

const listenerStopLine = "received signal, shutting down"

func listenerProgram() program {
	return program{
		name: "listener", module: "packages/envoy", pkg: "./cmd/listener", stopStatus: 1, stopLine: listenerStopLine,
		sessions: []string{listenerSession, listenerHolder, listenerKeptHolder, listenerSender},
		provision: func(t *testing.T, r *run) {
			listenertest.Provision(t, r.uri, nil)
		},
		drive: driveListener,
		check: checkListener,
	}
}

func driveListener(t *testing.T, r *run, binary string) (*process, string) {
	t.Helper()
	p, url := launchListener(t, "the listener", binary, runMachine, r.proxy.URL(), r.env()...)
	started := time.Now()

	stands := map[string]*listenertest.StandIn{}
	for _, session := range []string{listenerSession, listenerHolder, listenerKeptHolder} {
		conn := testnats.Connect(t, r.uri)
		t.Cleanup(conn.Close)
		stands[session] = listenertest.StartStandIn(t, conn, session, listenertest.Done)
		subscribeSession(t, url, session)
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

	sendToUnheldRole(t, url, stands[listenerKeptHolder])

	listenerCall(t, url, http.MethodDelete, "/v1/sessions/"+listenerSession, nil, http.StatusOK)

	p.holdUntil(t, started.Add(listenerRunLength))
	p.awaitSeries(t, url+"/metrics", keptSweepPasses, listenerRunLength)
	p.requireNoRelayPause(t, r.kind.label, stands)
	return p, url + "/metrics"
}

func launchListener(t *testing.T, name, binary, machine, natsURL string, environment ...string) (*process, string) {
	t.Helper()
	held := cmdtest.HoldPort(t)
	url := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machine,
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=" + listenerToken,
	}, environment...)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	p := startProcess(t, name, cmd)
	p.awaitHealthy(t, url+"/healthz", "healthy")
	return p, url
}

func subscribeSession(t *testing.T, url, session string) {
	t.Helper()
	listenerCall(t, url, http.MethodPost, "/v1/interests/subscribe", map[string]any{
		"session_id": session, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}, http.StatusOK)
}

func sendToUnheldRole(t *testing.T, url string, holder *listenertest.StandIn) string {
	t.Helper()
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
	awaitFrame(t, holder, "a send to a role no session holds")
	return answer
}

func (p *process) requireNoRelayPause(t *testing.T, label string, stands map[string]*listenertest.StandIn) {
	t.Helper()
	if strings.Contains(p.stderr.String()+p.stdout.String(), relayPaused) {
		t.Fatalf("%s: a relay of %s paused, so the run's requests hold its probe", label, p.name)
	}
	for session, stand := range stands {
		if stand.Probes() != 0 {
			t.Fatalf("%s: %s's stand-in received %d connection probes, which this traffic sends none of", label, session, stand.Probes())
		}
	}
}

func checkListener(t *testing.T, first, _, head observation) {
	t.Helper()
	if len(first.censusKeys) == 0 {
		t.Errorf("listener: the base with the census on wrote no key under %s, so this run cannot tell a producer that writes from one that does not", censusKeyPrefix)
	}
	checkListenerCensusKeys(t, head)
	if !slices.ContainsFunc(first.series, absenceSeries) {
		t.Errorf("listener: the base with the census on serves no envoy_absence_census_ series, so the series comparison cannot verify that the head dropped them")
	}
}

func checkListenerCensusKeys(t *testing.T, head observation) {
	t.Helper()
	if len(head.censusKeys) != 0 {
		t.Errorf("listener: the head, with %s, wrote the absence producer's records %q", censusSetting, head.censusKeys)
	}
	if len(head.censusKeysAfterExit) != 0 {
		t.Errorf("listener: after exit, the head, with %s, wrote the absence producer's records %q", censusSetting, head.censusKeysAfterExit)
	}
}

func envelope(topic, text string) contracts.Envelope {
	eventID := "evt-" + id.New()
	return contracts.Envelope{
		EventID: eventID, Source: "agent", SourceEventID: eventID, Topic: topic, DedupeKey: "headadds." + eventID,
		IssuedAt: contracts.NowMillis(), PayloadSummary: text, Payload: text, TraceID: "trace-" + eventID,
	}
}

func awaitFrame(t *testing.T, stand *listenertest.StandIn, text string) {
	t.Helper()
	for {
		frame := stand.Next(t)
		if bytes.Contains(frame.Msg.Data, []byte(text)) {
			return
		}
	}
}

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
