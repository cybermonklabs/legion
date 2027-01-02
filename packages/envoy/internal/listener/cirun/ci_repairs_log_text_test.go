package cirun

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func logTextMessage(topic string) contracts.Envelope {
	return listenerTestEnvelope(topic, "log-text-"+id.New())
}

func requireReason(t *testing.T, line map[string]any, want string) {
	t.Helper()
	if reason, _ := line["error"].(string); !strings.HasSuffix(reason, want) || want == "" && reason != "" {
		t.Errorf("the error of the line %v says %q, want it to end with %q, or no error where that is empty", line, reason, want)
	}
}

//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfTheListenersCIRepairsHoldsTheTextOfAnAnswer(t *testing.T) {
	defaults, events := parttest.CaptureLogs(t)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test", logs, logging.WithLevel(slog.LevelDebug))
	_, uri := testnats.Start(t)
	client, repairTopic := parttest.ConnectOwning(t, uri, parttest.AnsweredRequests(t)), contracts.GithubCIRepairSubject("acme", "widgets")
	repair := func(payload string) []byte {
		item := logTextMessage(repairTopic)
		item.Payload = payload
		return marshalListenerEnvelope(t, item)
	}
	read := func(kind, field string) []byte {
		return repair(`{"repair":true,"kind":"` + kind + `","repo":"acme/widgets","reason":"overdue",` + field + `}`)
	}
	commit := strings.Repeat("ab", 20)
	pastEveryFloat := `{"id":` + parttest.LogTextNumber + `e999}`
	answers := []struct {
		data    []byte
		outcome eventline.AckOutcome
		error   string
		kind    any
		head    any
		object  any
	}{
		{parttest.LogTextUnreadable(repairTopic, `"issued_at":`+parttest.LogTextNumber), eventline.AckGiveUp, "is no int64", nil, nil, nil},
		{repair(parttest.LogTextRune), eventline.AckGiveUp, "the JSON is malformed at byte 2", nil, nil, nil},
		{repair(`{"repair":true,"kind":"check_run","repo":"` + parttest.LogTextWords + `"}`), eventline.AckGiveUp, "its repo names no owner", nil, nil, nil},
		{repair(`{"repair":true,"kind":"check_run","repo":"acme/widgets","reason":"` + parttest.LogTextWords + `"}`), eventline.AckGiveUp, "it was read for no reason a repair has", nil, nil, nil},
		{read(contracts.GithubCheckRun, `"read_at":"`+parttest.LogTextWords+`"`), eventline.AckGiveUp, "the JSON holds a value that its field does not take", nil, nil, nil},
		{read(contracts.GithubCheckRun, `"body":`+pastEveryFloat), eventline.AckGiveUp, "is no float64", contracts.GithubCheckRun, nil, ""},
		{read(contracts.GithubWorkflowRun, `"body":`+pastEveryFloat), eventline.AckGiveUp, "is no float64", contracts.GithubWorkflowRun, nil, ""},
		{read(contracts.GithubStatusKind, `"body":{"statuses":[`+pastEveryFloat+`]}`), eventline.AckGiveUp, "is no float64", contracts.GithubStatusKind, nil, ""},
		{read(contracts.GithubCheckRun, `"body":{"head_sha":"abc","id":{"text":"`+parttest.LogTextWords+`"}}`), eventline.AckAck, "", contracts.GithubCheckRun, nil, ""},
		{read(contracts.GithubLaneStartCoverKind, `"head_sha":"`+commit+`","object_name":"`+parttest.LogTextWords+`","body":{}`), eventline.AckAck, "", contracts.GithubLaneStartCoverKind, commit, nil},
		{read(contracts.GithubStatusKind, `"head_sha":"`+parttest.LogTextWords+`","object_name":"build"`), eventline.AckAck, "", contracts.GithubStatusKind, nil, "build"},
		{read(parttest.LogTextWords, `"object_name":"`+parttest.LogTextWords+`","body":{}`), eventline.AckAck, "", "unknown", nil, nil},
	}

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	stopped := StartRepairs(ctx, client, nil, "", logger.Slog())
	awaitDurable(t, client, bus.ListenerCIRepairsDurable, "the listener to create its durable for the CI repairs", func(*natsgo.ConsumerInfo) bool { return true })
	last, want := uint64(0), map[float64]string{}
	for _, answer := range answers {
		ack, err := client.JS().Publish(repairTopic, answer.data)
		if err != nil {
			t.Fatalf("publish the CI repair answer %s: %v", answer.data, err)
		}
		last, want[float64(ack.Sequence)] = ack.Sequence, string(answer.outcome)
	}
	awaitDurable(t, client, bus.ListenerCIRepairsDurable, fmt.Sprintf("the durable to have acknowledged through %d", last), func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= last
	})
	cancel()
	testwait.Receive(t, "the repairs fold to stop", stopped)

	settled := map[float64]string{}
	for _, line := range linesOf(events.Entries(t), "envoy.durable_ack", nil) {
		settled[line["stream_seq"].(float64)] = line["outcome"].(string)
	}
	if !maps.Equal(settled, want) {
		t.Fatalf("UNKNOWN: the event lines settle the answers %v, want %v", settled, want)
	}
	for _, answer := range answers {
		var sent struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(answer.data, &sent); err != nil || sent.EventID == "" {
			t.Fatalf("read the event id of the CI repair answer %s: %v", answer.data, err)
		}
		lines := parttest.Lines(logs.String(), "listener ci repairs: acknowledged an answer unread", map[string]any{"topic": repairTopic, "event_id": sent.EventID})
		if len(lines) == 0 {
			t.Errorf("no line says that the CI repair answer %s was acknowledged unread and names its topic and its event: %s", answer.data, logs.String())
		}
		for _, line := range lines {
			requireReason(t, line, answer.error)
			for key, want := range map[string]any{"kind": answer.kind, "head_sha": answer.head, "object_name": answer.object} {
				if got, present := line[key]; got != want || present != (want != nil) {
					t.Errorf("the line of the CI repair answer %s gives the %s %#v (present: %t), want %#v", answer.data, key, got, present, want)
				}
			}
		}
	}
	if !strings.Contains(defaults.String(), "github ci check run skipped") {
		t.Fatalf("UNKNOWN: no line says that a check run without a usable id was left out: %s", defaults.String())
	}
	parttest.RequireNoLogText(t, map[string]string{"own logger": logs.String(), "default logger": defaults.String(), "event lines": string(events.Bytes())})
}

func listenerTestEnvelope(topic, dedupeKey string) contracts.Envelope {
	return contracts.Envelope{
		EventID:        id.New(),
		Source:         "agent",
		SourceEventID:  "source-event",
		Topic:          topic,
		DedupeKey:      dedupeKey,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a summary of " + parttest.LogTextWords,
		Payload:        `{"text":"` + parttest.LogTextWords + `"}`,
		TraceID:        id.New(),
	}
}

func marshalListenerEnvelope(t *testing.T, item contracts.Envelope) []byte {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return data
}
