package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func mixtureFixture() MixtureInput {
	const subject = "notifications.agent.synthetic"
	member := func(name, window string, width int) MixtureMember {
		return MixtureMember{
			ID: name, Class: "agent", Family: "notifications.agent.>", Label: "model",
			Constructor: "packages/envoy/internal/contracts/message_envelope.go::MessageEnvelope; packages/envoy/internal/bus/nats.go::ForwardMsgID",
			Formula:     "publish.<hex>:<subject>", Count: 4, Window: window,
			SubjectBytes: len(subject), IDBytes: len("publish.") + width + 1 + len(subject),
			Packet: MixturePacket{
				Envelope: "message", IDForm: "forward",
				SubjectTemplate: []MixtureSegment{{Kind: "literal", Value: subject}},
				KeyTemplate: []MixtureSegment{
					{Kind: "literal", Value: "publish."},
					{Kind: "token", Type: "hex", Bytes: width, Nonce: true},
				},
			},
		}
	}
	return MixtureInput{
		Schema: mixtureSchema, Status: "complete", Boundaries: []string{},
		Capture:      MixtureCapture{TarSHA256: strings.Repeat("a", 64), Initial: 5, Union: 4, Drift: 1, Subjects: 1},
		Heads:        MixtureHeads{Capture: strings.Repeat("b", 40), RigBase: strings.Repeat("c", 40)},
		PayloadBytes: 512, PayloadSource: "synthetic test fixture",
		WindowInterpretation: "longest: each class's longest eligible form; mixture: per-subject widths",
		Members:              []MixtureMember{member("long", "longest", 12), member("short", "mixture", 8)},
	}
}

func TestMixtureParserRefusesIncompleteOrInexactInputs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(*MixtureInput)
	}{
		{"schema", func(in *MixtureInput) { in.Schema = "natsmem-mixture/v2" }},
		{"incomplete", func(in *MixtureInput) { in.Status = "incomplete" }},
		{"boundary", func(in *MixtureInput) { in.Boundaries = []string{"unresolved followed-wake component"} }},
		{"duplicate", func(in *MixtureInput) { in.Members[1].ID = in.Members[0].ID }},
		{"count", func(in *MixtureInput) { in.Members[0].Count = 0 }},
		{"subject-width", func(in *MixtureInput) { in.Members[0].SubjectBytes = 0 }},
		{"id-width", func(in *MixtureInput) { in.Members[0].IDBytes = 0 }},
		{"built-width", func(in *MixtureInput) { in.Members[0].IDBytes++ }},
		{"nonce-missing", func(in *MixtureInput) { in.Members[0].Packet.KeyTemplate[1].Nonce = false }},
		{"nonce-too-short", func(in *MixtureInput) {
			in.Members[0].Count = 100
			in.Members[0].Packet.KeyTemplate[1].Bytes = 1
		}},
		{"uuid-width", func(in *MixtureInput) { in.Members[0].Packet.KeyTemplate[1].Type = "uuid" }},
		{"window", func(in *MixtureInput) { in.Members[0].Window = "partial" }},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			input := mixtureFixture()
			row.edit(&input)
			data, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseMixture(data); err == nil {
				t.Fatalf("accepted %s", row.name)
			}
		})
	}
	data, err := json.Marshal(mixtureFixture())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseMixture(data); err != nil {
		t.Fatal(err)
	}
	unknown := strings.Replace(string(data), `"schema":`, `"stopped_members":[],"schema":`, 1)
	for _, bad := range []string{unknown, string(data) + `{}`} {
		if _, err := parseMixture([]byte(bad)); err == nil {
			t.Fatal("accepted unknown partial-table fields or trailing JSON")
		}
	}
}

func TestSourceFormIDsHaveExactWidthsAndUniqueCounters(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	builder := SourcePacketBuilder{}
	for i, member := range mixtureFixture().Members {
		for sequence := 1; sequence <= 100; sequence++ {
			msg, err := builder.Build(member, uint64(i*100+sequence), false, 512)
			if err != nil {
				t.Fatal(err)
			}
			id := msg.Header.Get(jetstream.MsgIDHeader)
			if len(id) != member.IDBytes || len(msg.Subject) != member.SubjectBytes || seen[id] || !strings.HasPrefix(id, "publish.") || !strings.HasSuffix(id, ":"+msg.Subject) {
				t.Fatalf("inexact, repeated or non-source-form ID %q", id)
			}
			seen[id] = true
		}
	}
	for _, kind := range []string{"hex", "decimal", "sequence", "uuid", "upstream"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			segment := MixtureSegment{Kind: "token", Type: kind, Bytes: 12, Nonce: true}
			if kind == "uuid" {
				segment.Bytes = 36
			}
			seen := map[string]bool{}
			for i := uint64(1); i <= 300; i++ {
				value, err := segment.render(i, false)
				if err != nil || len(value) != segment.Bytes || seen[value] {
					t.Fatalf("token %d: length %d repeated=%t error=%v", i, len(value), seen[value], err)
				}
				seen[value] = true
			}
		})
	}
}

func slackBoundaryFixture() MixtureMember {
	subject := "notifications.slack." + strings.Repeat("t", 11) + "." + strings.Repeat("c", 11) + ".message"
	return MixtureMember{
		ID: "slack-bound", Class: "slack_channel_message", Family: "notifications.slack.>", Label: "source_bound",
		Constructor: "packages/envoy/internal/contracts/normalize.go::SlackEnvelope; packages/envoy/internal/bus/nats.go::ForwardMsgID",
		Formula:     "slack.<E>:<subject>", Count: 1, Window: "longest", SubjectBytes: len(subject), IDBytes: 65508, HeaderBound: true,
		Packet: MixturePacket{
			Envelope: "slack", IDForm: "forward", SubjectTemplate: []MixtureSegment{{Kind: "literal", Value: subject}},
			KeyTemplate: []MixtureSegment{{Kind: "literal", Value: "slack."}, {Kind: "token", Type: "upstream", Bytes: 65508 - 7 - len(subject), Nonce: true}},
		},
	}
}

func TestBoundaryControlRequiresExactErrorAndUnchangedState(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pass", "bound-refused", "bound-duplicate", "wrong-code", "longer-acknowledged", "changed-count", "changed-sequence"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			member := slackBoundaryFixture()
			bound, err := (SourcePacketBuilder{}).Build(member, 1, false, 1837)
			if err != nil {
				t.Fatal(err)
			}
			longer, err := (SourcePacketBuilder{}).Build(member, 1, true, 1837)
			if err != nil {
				t.Fatal(err)
			}
			state, calls := StreamState{Streams: 1}, 0
			publish := func(_ context.Context, _ *nats.Msg) (*jetstream.PubAck, error) {
				calls++
				if calls == 1 {
					if mode == "bound-refused" {
						return nil, errors.New("bound packet refused")
					}
					state.Messages, state.LastSeq = 1, 1
					return &jetstream.PubAck{Sequence: 1, Duplicate: mode == "bound-duplicate"}, nil
				}
				if mode == "longer-acknowledged" {
					return &jetstream.PubAck{Sequence: 2}, nil
				}
				if mode == "changed-count" {
					state.Messages++
				}
				if mode == "changed-sequence" {
					state.LastSeq++
				}
				code := jetstream.ErrorCode(10097)
				if mode == "wrong-code" {
					code = 10054
				}
				return nil, &jetstream.APIError{Code: 400, ErrorCode: code, Description: "synthetic refusal"}
			}
			out, err := boundaryControl(t.Context(), member, bound, longer, 1048576, -1, publish,
				func(context.Context) (StreamState, error) { return state, nil })
			if (err == nil) != (mode == "pass") || out.Passed != (mode == "pass") {
				t.Fatalf("mode=%s outcome=%+v error=%v", mode, out, err)
			}
		})
	}
}

// The table writes a Slack thread member's team, channel and thread as upstream tokens too; the
// boundary control lengthens the key's nonce alone, so the subject stays and the ID grows by one.
func TestSlackBoundaryLengthensOnlyTheKeysNonce(t *testing.T) {
	t.Parallel()
	upstream := func(bytes int, nonce bool) MixtureSegment {
		return MixtureSegment{Kind: "token", Type: "upstream", Bytes: bytes, Nonce: nonce}
	}
	member := slackBoundaryFixture()
	member.Packet.SubjectTemplate = []MixtureSegment{
		{Kind: "literal", Value: "notifications.slack."}, upstream(11, false), {Kind: "literal", Value: "."}, upstream(11, false),
		{Kind: "literal", Value: ".thread."}, upstream(17, false), {Kind: "literal", Value: ".message"},
	}
	member.SubjectBytes = 76
	member.Packet.KeyTemplate = []MixtureSegment{{Kind: "literal", Value: "slack."}, upstream(65508-7-76, true)}
	if err := member.validate(); err != nil {
		t.Fatal(err)
	}
	bound, err := (SourcePacketBuilder{}).Build(member, 3, false, 1837)
	if err != nil {
		t.Fatal(err)
	}
	longer, err := (SourcePacketBuilder{}).Build(member, 3, true, 1837)
	if err != nil {
		t.Fatal(err)
	}
	if bound.Subject != longer.Subject || packetAccounting(bound).HeaderBytes != 65535 || packetAccounting(longer).HeaderBytes != 65536 || len(longer.Data) != len(bound.Data)+2 {
		t.Fatalf("the +1 control changed the subject or more than the key: %s / %s, headers %d / %d, bodies %d / %d",
			bound.Subject, longer.Subject, packetAccounting(bound).HeaderBytes, packetAccounting(longer).HeaderBytes, len(bound.Data), len(longer.Data))
	}
}

func TestSlackBoundaryUsesRealConstructorOnThreeServerPath(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	nc := testnats.Connect(t, cluster.URL(), nats.Name("natsmem-test-slack-boundary"))
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "BOUNDARY", Subjects: []string{"notifications.slack.>"}, Replicas: 3, Storage: jetstream.FileStorage, MaxMsgSize: -1})
	if err != nil {
		t.Fatal(err)
	}
	member := slackBoundaryFixture()
	bound, err := (SourcePacketBuilder{}).Build(member, 1, false, 1837)
	if err != nil {
		t.Fatal(err)
	}
	longer, err := (SourcePacketBuilder{}).Build(member, 1, true, 1837)
	if err != nil {
		t.Fatal(err)
	}
	out, err := boundaryControl(ctx, member, bound, longer, nc.MaxPayload(), -1,
		func(ctx context.Context, msg *nats.Msg) (*jetstream.PubAck, error) { return js.PublishMsg(ctx, msg) },
		func(ctx context.Context) (StreamState, error) {
			info, err := stream.Info(ctx)
			if err != nil {
				return StreamState{}, err
			}
			return streamState(info), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Passed || out.RefusalErrorCode != 10097 || out.Bound.HeaderBytes != 65535 || out.Longer.HeaderBytes != 65536 || out.Bound.BodyBytes < 2*(member.IDBytes-member.SubjectBytes-7) {
		t.Fatalf("missing actual constructor/codec evidence: %+v", out)
	}
}

func TestRigGatesRefuseWrongCountVersionAndIdentity(t *testing.T) {
	t.Parallel()
	cfg := Config{NATSURL: "nats://n1:4222,nats://n2:4222,nats://n3:4222", Replicas: 3}
	for i := range 3 {
		cfg.Servers = append(cfg.Servers, ServerConfig{MonitorURL: fmt.Sprintf("http://n%d:8222", i), ProfileURL: fmt.Sprintf("http://n%d:6060", i)})
	}
	if err := cfg.serverListGate(); err != nil {
		t.Fatal(err)
	}
	wrong := cfg
	wrong.Servers = wrong.Servers[:2]
	if err := wrong.serverListGate(); err == nil || !strings.Contains(err.Error(), "2") {
		t.Fatalf("accepted wrong server count: %v", err)
	}
	wrong = cfg
	wrong.Replicas = 1
	if err := wrong.serverListGate(); err == nil {
		t.Fatal("accepted one replica")
	}
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"server_name":"wrong-version","server_id":"id1","version":"2.15.2"}`)
	}))
	defer monitor.Close()
	cfg.Servers[0].MonitorURL = monitor.URL
	r := &rig{cfg: cfg, client: monitor.Client()}
	if _, err := r.gateServers(t.Context()); err == nil || !strings.Contains(err.Error(), "2.15.2") {
		t.Fatalf("accepted wrong version or lost actual reading: %v", err)
	}
	r.names = []string{"one", "two", "three"}
	if _, err := r.gateStream(&jetstream.StreamInfo{Config: jetstream.StreamConfig{Replicas: 1}}); err == nil {
		t.Fatal("accepted stream readback with one replica")
	}
}

func TestContinuousTwoWindowRunKeepsOrderingAndProvesTurnover(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	nc := testnats.Connect(t, cluster.URL(), nats.Name("natsmem-test-two-window"))
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	input := mixtureFixture()
	ctx := testwait.Context(t)
	// Long enough that expiry-timer lag and scheduling remain within the two settle margins.
	const window = 3 * time.Second
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: "TWOWINDOW", Subjects: []string{"notifications.agent.synthetic"}, Replicas: 3, Storage: jetstream.FileStorage, MaxAge: window, Duplicates: window})
	if err != nil {
		t.Fatal(err)
	}
	spy, err := nc.SubscribeSync("notifications.agent.synthetic")
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	r := &rig{cfg: Config{PerID: PerIDConfig{Window: window}, Settle: 500 * time.Millisecond, ForcedSampleEvery: 20 * time.Millisecond, SampleEvery: 20 * time.Millisecond, PublishWindow: 4}, heap: true, nc: nc, js: js, client: &http.Client{Transport: transport}}
	before := make([]Reading, 3)
	for i, server := range cluster.Servers {
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/varz":
				fmt.Fprint(w, `{"mem":1024}`)
			case "/debug/pprof/heap":
				if req.URL.Query().Get("debug") == "1" {
					fmt.Fprint(w, "# runtime.MemStats\n# NumGC = 1\n# TotalAlloc = 4096\n# HeapAlloc = 1024\n# NextGC = 8192\n")
				} else if err := testHeap(w, 1024, 0); err != nil {
					t.Error(err)
				}
			default:
				http.NotFound(w, req)
			}
		}))
		t.Cleanup(endpoint.Close)
		r.cfg.Servers = append(r.cfg.Servers, ServerConfig{MonitorURL: endpoint.URL, ProfileURL: endpoint.URL})
		r.names = append(r.names, server.Name())
		before[i] = Reading{Heap: 1024, VarzMem: 1024, NumGC: 1}
	}
	var out MixtureResult
	if err := r.measureMixture(ctx, "TWOWINDOW", input, before, &out); err != nil {
		t.Fatal(err)
	}
	if out.LiveIDs != 4 || len(out.Windows) != 2 || out.Windows[0].Name != "longest" || out.Windows[1].Name != "mixture" || out.Windows[0].IDAcknowledged != 4 || out.Windows[1].NoIDRecords != 0 || !out.Windows[0].CheckpointAt.Before(out.Windows[1].FirstPublish) || out.Windows[1].FirstSequence != 5 || out.Windows[1].State.LastSeq != 8 || out.Windows[1].State.Messages != 4 {
		t.Fatalf("missing ordered complete turnover: %+v", out.Windows)
	}
	if out.WholeRun.EndedAt.Sub(out.WholeRun.StartedAt) < 2*window || len(out.WholeRun.Servers) != 3 || out.WholeRun.Samples < 2 {
		t.Fatalf("sampler did not span the whole two-window run: %+v", out.WholeRun)
	}
	seen := map[string]bool{}
	for i := range 8 {
		msg, err := spy.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		member := input.Members[i/4]
		id := msg.Header.Get(jetstream.MsgIDHeader)
		if len(id) != member.IDBytes || seen[id] {
			t.Fatalf("publish %d has inexact or repeated ID", i)
		}
		seen[id] = true
	}
}

func TestRawCASRecordPreviewCarriesNoIDAndTheFirstExpectation(t *testing.T) {
	t.Parallel()
	member := casFixture("takeover", "packages/envoy/internal/bus/takeover.go::WriteTakeoverRecordAt", "notifications.envoy.takeover.synthetic.previous.attempt")
	msg, err := (SourcePacketBuilder{}).Build(member, 1, false, 1837)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := msg.Header[jetstream.MsgIDHeader]; ok || msg.Header.Get(nats.ExpectedLastSubjSeqHdr) != "0" || packetAccounting(msg).IDBytes != 0 {
		t.Fatalf("CAS preview minted an ID or lost the first write's expectation: %v", msg.Header)
	}
	member.Packet.SubjectTemplate = []MixtureSegment{{Kind: "literal", Value: "notifications.agent.synthetic"}}
	member.SubjectBytes = len("notifications.agent.synthetic")
	if _, err := (SourcePacketBuilder{}).Build(member, 1, false, 1837); err == nil {
		t.Fatal("a takeover record was accepted off its takeover lane")
	}
}
