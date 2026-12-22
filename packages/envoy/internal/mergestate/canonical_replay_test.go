package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/modelreplay"
)

// This is a trace driver, not a second state machine: each action calls production code.
// The optional extra ITF file is for planted-fault controls and never replaces healthy traces.
func TestMergeStateCanonicalDiscoveryAgreesWithTheModel(t *testing.T) {
	runner := modelreplay.Quint(t)
	for _, module := range []string{"stall_notice_envoy_namespace_single", "stall_notice_envoy_namespace_ambiguous"} {
		t.Run(module, func(t *testing.T) {
			traces := runner.Run(t, modelreplay.RunOptions{Main: "tests/models/stall-notice-envoy/namespace_replay.qnt", Module: module, Seed: "0x51a7", Traces: 1, Samples: 1, Steps: 10})
			if len(traces) != 1 || len(traces[0].States) != 11 {
				t.Fatalf("incomplete namespace trace: %+v", traces)
			}
			replayCanonicalTrace(t, traces[0])
		})
	}
	if path := os.Getenv("ENVOY_MERGE_STATE_CANONICAL_TRACE"); path != "" {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		trace, err := modelreplay.ReadITF(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Run("extra-model-trace", func(t *testing.T) { replayCanonicalTrace(t, trace) })
	}
}

type canonicalReplaySubscribers struct{ subject PullRequest }

func (s canonicalReplaySubscribers) Sessions(p PullRequest) []string {
	if Topic(p) == Topic(s.subject) {
		return []string{"s1"}
	}
	return nil
}
func (s canonicalReplaySubscribers) Subscriptions() ([]Subscription, error) {
	return []Subscription{{PullRequest: s.subject, Sessions: []string{"s1"}}}, nil
}

type canonicalReplayGitHub struct{ reads map[string]string }

func (g *canonicalReplayGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	if err := CheckNumbers(numbers); err != nil {
		return nil, err
	}
	canonical := owner + "/" + repo
	id := ""
	switch canonical {
	case "acme/site.io":
		id = "A"
	case "acme/site_io":
		id = "B"
	default:
		return nil, fmt.Errorf("queried repository outside the catalog: %s", canonical)
	}
	g.reads[id] = canonical
	out := map[string]Answer{}
	for _, n := range numbers {
		out[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "head0", Base: "main", Mergeable: Conflicting}
	}
	return out, nil
}

func canonicalTraceVar(state modelreplay.State, name string) modelreplay.Record {
	for key, value := range state.Vars {
		if key == name || strings.HasSuffix(key, "::"+name) {
			return value.(modelreplay.Record)
		}
	}
	panic("trace has no " + name + " record")
}
func canonicalPairs(value modelreplay.Value) map[string]string {
	out := map[string]string{}
	for _, item := range value.(modelreplay.Set) {
		pair := item.(modelreplay.Tuple)
		out[pair[0].(string)] = pair[1].(string)
	}
	return out
}
func sameCanonicalPairs(got, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for id, repo := range want {
		if got[id] != repo {
			return false
		}
	}
	return true
}

func replayCanonicalTrace(t *testing.T, trace modelreplay.Trace) {
	t.Helper()
	if len(trace.States) < 2 {
		t.Fatal("namespace control enumerated no transitions")
	}
	n := canonicalTraceVar(trace.States[0], "env")["namespace"].(modelreplay.Record)
	var repositories []string
	for _, item := range n["catalog"].(modelreplay.Set) {
		repositories = append(repositories, item.(modelreplay.Tuple)[1].(string))
	}
	if len(repositories) == 0 {
		t.Fatal("namespace trace has no authoritative catalog")
	}
	_, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &Bound{Client: client}
	subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	now := time.Unix(100, 0)
	listener := &Listener{Bucket: bucket, Subscribers: canonicalReplaySubscribers{subject}, Publisher: client, Now: func() time.Time { return now }}
	github := &canonicalReplayGitHub{reads: map[string]string{}}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Now: listener.Now, NewResolver: func() RepositoryResolver {
		return NewRepositoryResolver(&mergeCatalog{repositories: repositories})
	}}
	consumer, err := client.JS().PullSubscribe(contracts.LegacyAgentSubject("s1"), "canonical-replay", nats.DeliverNew(), nats.ManualAck())
	if err != nil {
		t.Fatal(err)
	}
	received := map[string]bool{}
	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		if state.Index == 0 {
			return nil
		}
		switch state.Action {
		case "requestNamespace":
			err = listener.Scan()
		case "discoverNamespace", "readPass":
			reader.Pass(t.Context())
		case "applyPass": // Reader.Pass applies its answers before returning.
		case "tick":
			now = now.Add(ScanInterval)
		case "publishNamespace":
			err = listener.PublishPending(t.Context())
		case "deliverNamespace":
			want := canonicalTraceVar(state, "watch")["receipts"].(modelreplay.Set)
			if len(want) == 0 {
				return fmt.Errorf("delivery trace expects no receipts")
			}
			var messages []*nats.Msg
			messages, err = fetchCopies(testwait.Context(t), consumer, len(want))
			for _, message := range messages {
				var envelope contracts.Envelope
				if e := json.Unmarshal(message.Data, &envelope); e != nil {
					return e
				}
				var payload Payload
				if e := json.Unmarshal([]byte(envelope.Payload), &payload); e != nil {
					return e
				}
				if payload.HeadSHA != "head0" || payload.Number != "1" || received[payload.Repo] || !slices.Contains(repositories, payload.Repo) {
					return fmt.Errorf("wrong or duplicate canonical receipt: %+v", payload)
				}
				received[payload.Repo] = true
				if e := message.AckSync(); e != nil {
					return e
				}
			}
			if len(received) != len(want) {
				return fmt.Errorf("canonical receipts=%v, model count=%d", received, len(want))
			}
		default:
			return fmt.Errorf("unhandled namespace action %q", state.Action)
		}
		if err != nil {
			return err
		}
		watch := canonicalTraceVar(state, "watch")
		wantReads := canonicalPairs(watch["canonicalReads"])
		if !sameCanonicalPairs(github.reads, wantReads) {
			return fmt.Errorf("GraphQL canonical targets %v, model %v", github.reads, wantReads)
		}
		// Inspect the actual stored envelopes, not a model-derived publication counter.
		if state.Action == "publishNamespace" || state.Action == "deliverNamespace" {
			want := canonicalPairs(watch["canonicalPublishes"])
			got := map[string]string{}
			info, e := client.JS().StreamInfo(bus.Stream)
			if e != nil {
				return e
			}
			for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
				message, e := client.JS().GetMsg(bus.Stream, seq)
				if errors.Is(e, nats.ErrMsgNotFound) {
					continue
				}
				if e != nil {
					return e
				}
				if message.Subject != contracts.LegacyAgentSubject("s1") {
					continue
				}
				var envelope contracts.Envelope
				if e = json.Unmarshal(message.Data, &envelope); e != nil {
					return e
				}
				var payload Payload
				if e = json.Unmarshal([]byte(envelope.Payload), &payload); e != nil {
					return e
				}
				id := "A"
				if payload.Repo == "acme/site_io" {
					id = "B"
				}
				if _, exists := got[id]; exists {
					return fmt.Errorf("duplicate stored canonical copy for %s", id)
				}
				got[id] = payload.Repo
			}
			if !sameCanonicalPairs(got, want) {
				return fmt.Errorf("stored canonical copies %v, model %v", got, want)
			}
		}
		return nil
	})
}

// fetchCopies reads n messages from a pull consumer with waiting pulls bound by ctx, the test's own
// deadline: a stored copy may reach the consumer's pending count after its publish is acknowledged.
func fetchCopies(ctx context.Context, consumer *nats.Subscription, n int) ([]*nats.Msg, error) {
	var messages []*nats.Msg
	for len(messages) < n {
		batch, err := consumer.Fetch(n-len(messages), nats.Context(ctx))
		if err != nil {
			return messages, err
		}
		messages = append(messages, batch...)
	}
	return messages, nil
}
