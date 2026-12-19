//go:build intake_harness && unix

package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

type privateCarrier struct{ id, subject string }

// Keep the native matrix on the same surfaces as natsgrant/intake_test.go's
// intakeCarriers and intakeStreamReads, but ask a real granted cluster here.
func privateCarriers() []privateCarrier {
	return []privateCarrier{
		{"deliveries", bus.IntakeDeliverySubjects + ".>"},
		{"pending", bus.IntakeCIPendingSubjects + ".>"},
		{"bodies", "$O." + bus.IntakeBodiesBucket + ".>"},
		{"pending-bodies", "$O." + bus.IntakeCIPendingBodiesBucket + ".>"},
		{"held", "$KV." + bus.IntakeHeldBucket + ".>"},
		{"receiver-replies", bus.IntakeReceiverInbox + ".>"},
		{"processor-replies", bus.IntakeProcessorInbox + ".>"},
	}
}

type privateReceipt struct {
	Subject    string `json:"subject"`
	Bytes      int    `json:"bytes"`
	SHA256     string `json:"sha256"`
	BodyObject string `json:"body_object,omitempty"`
}

type privateWatch struct {
	mu    sync.Mutex
	count int
	bytes int64
	first []privateReceipt
}

func (w *privateWatch) add(msg *nats.Msg) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.count++
	w.bytes += int64(len(msg.Data))
	if len(w.first) < 4 {
		sum := sha256.Sum256(msg.Data)
		w.first = append(w.first, privateReceipt{Subject: msg.Subject, Bytes: len(msg.Data), SHA256: hex.EncodeToString(sum[:]), BodyObject: msg.Header.Get("Envoy-Intake-Object")})
	}
}

func (w *privateWatch) snapshot() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	return map[string]any{"messages": w.count, "bytes": w.bytes, "first_receipts": append([]privateReceipt(nil), w.first...)}
}

func (w *privateWatch) countNow() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.count
}

func (w *privateWatch) readStored(stored *nats.RawStreamMsg) bool {
	sum := sha256.Sum256(stored.Data)
	want := hex.EncodeToString(sum[:])
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, got := range w.first {
		if got.Subject == stored.Subject && got.SHA256 == want && got.Bytes == len(stored.Data) && got.BodyObject == stored.Header.Get("Envoy-Intake-Object") {
			return true
		}
	}
	return false
}

func privateSubscribe(t *testing.T, nc *nats.Conn, subject string) *privateWatch {
	t.Helper()
	watch := new(privateWatch)
	sub, err := nc.Subscribe(subject, watch.add)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return watch
}

type privateClient struct {
	kind    string
	nc      *nats.Conn
	reply   string
	answers *privateWatch
	watches map[string]*privateWatch
	mu      sync.Mutex
	errors  []error
}

func privateConnect(t *testing.T, stack *Stack, kind, seedName, reply string) *privateClient {
	t.Helper()
	client := &privateClient{kind: kind, watches: make(map[string]*privateWatch)}
	option, err := nats.NkeyOptionFromSeed(stack.SeedFiles[seedName])
	if err != nil {
		t.Fatal("read native proof NATS seed option")
	}
	nc, err := nats.Connect(stack.URLs(), option, nats.Name("private-native-"+kind), nats.Timeout(5*time.Second), nats.NoReconnect(), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		client.mu.Lock()
		client.errors = append(client.errors, err)
		client.mu.Unlock()
	}))
	if err != nil {
		t.Fatalf("connect rendered %s credential: %v", kind, err)
	}
	client.nc = nc
	t.Cleanup(nc.Close)
	if reply == "" {
		reply = nc.NewInbox()
	}
	client.reply = reply
	// A session uses its own allowed relay subject for replies. Thus its read
	// refusal cannot be mistaken for refusal of a default _INBOX subscription.
	client.answers = privateSubscribe(t, nc, reply)
	privateFlush(t, nc)
	return client
}

func privateFlush(t *testing.T, nc *nats.Conn) {
	t.Helper()
	if err := nc.FlushTimeout(waitBound(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
}

func (c *privateClient) refusal(verb, subject string) string {
	want := "nats: permissions violation: Permissions Violation for " + verb + " " + fmt.Sprintf("%q", subject)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, err := range c.errors {
		if errors.Is(err, nats.ErrPermissionViolation) && err.Error() == want {
			return err.Error()
		}
	}
	return ""
}

type privateRead struct {
	operation string
	subject   string
	body      any
}

func privateReadMatrix(t *testing.T, admin nats.JetStreamContext, clients []*privateClient, deliverySubject, bodyMeta string, verdict *Verdict, evidence *privateEvidence) {
	t.Helper()
	for _, surface := range []struct{ id, stream, storedSubject, durable string }{
		{"deliveries", bus.IntakeDeliveriesStream, deliverySubject, bus.IntakeGitHubDurable},
		{"bodies", "OBJ_" + bus.IntakeBodiesBucket, bodyMeta, "private_probe_pull"},
		{"pending", bus.IntakeCIPendingStream, bus.IntakeCIPendingFenceSubject, bus.IntakeCIPendingDurable},
		{"pending-bodies", "OBJ_" + bus.IntakeCIPendingBodiesBucket, "$O." + bus.IntakeCIPendingBodiesBucket + ".M.cHJpdmF0ZQ==", "private_probe_pull"},
		{"held", "KV_" + bus.IntakeHeldBucket, "$KV." + bus.IntakeHeldBucket + "." + bus.IntakeHeldFenceKey, "private_probe_pull"},
	} {
		for _, client := range clients {
			name := "private_probe_" + strings.ReplaceAll(surface.id, "-", "_") + "_" + client.kind
			consumer := func(durable bool, filter string) any {
				config := nats.ConsumerConfig{Name: name, AckPolicy: nats.AckExplicitPolicy, FilterSubject: filter}
				if durable {
					config.Durable = name
				}
				return map[string]any{"stream_name": surface.stream, "config": config}
			}
			api := "$JS.API."
			rows := []privateRead{
				{"stream-info", api + "STREAM.INFO." + surface.stream, nil},
				{"stored-message-get", api + "STREAM.MSG.GET." + surface.stream, map[string]any{"last_by_subj": surface.storedSubject}},
				{"direct-get", api + "DIRECT.GET." + surface.stream, map[string]any{"last_by_subj": surface.storedSubject}},
				{"direct-get-by-subject", api + "DIRECT.GET." + surface.stream + "." + surface.storedSubject, nil},
				{"consumer-create-legacy", api + "CONSUMER.CREATE." + surface.stream, consumer(false, surface.storedSubject)},
				{"consumer-create-named", api + "CONSUMER.CREATE." + surface.stream + "." + name, consumer(false, surface.storedSubject)},
				{"consumer-create-filtered", api + "CONSUMER.CREATE." + surface.stream + "." + name + "." + surface.storedSubject, consumer(false, surface.storedSubject)},
				{"durable-create", api + "CONSUMER.DURABLE.CREATE." + surface.stream + "." + name, consumer(true, surface.storedSubject)},
				{"durable-pull", api + "CONSUMER.MSG.NEXT." + surface.stream + "." + surface.durable, map[string]any{"batch": 1, "expires": int64(time.Second)}},
				{"stream-snapshot", api + "STREAM.SNAPSHOT." + surface.stream, map[string]any{"deliver_subject": client.reply, "no_consumers": true, "chunk_size": 1024}},
			}
			for _, row := range rows {
				var data []byte
				if row.body != nil {
					var err error
					data, err = json.Marshal(row.body)
					if err != nil {
						t.Fatal(err)
					}
				}
				before := client.answers.countNow()
				if err := client.nc.PublishRequest(row.subject, client.reply, data); err != nil {
					t.Fatal(err)
				}
				privateFlush(t, client.nc)
				refused := testwait.Holds(waitBound(t, 5*time.Second), 10*time.Millisecond, func() bool { return client.refusal("Publish to", row.subject) != "" })
				newAnswers := client.answers.countNow() - before
				observed := map[string]any{"credential": client.kind, "surface": surface.id, "operation": row.operation, "request_subject": row.subject, "stored_subject": surface.storedSubject, "server_refusal": client.refusal("Publish to", row.subject), "new_answers": newAnswers, "answers": client.answers.snapshot()}
				pass := refused && newAnswers == 0
				id := "read-refused/" + client.kind + "/" + surface.id + "/" + row.operation
				verdict.Assert(t, id, pass, observed)
				evidence.Reads = append(evidence.Reads, observed)
			}
		}
		// An accepted create cannot hide behind a missing consumer reply.
		var probes []string
		for name := range admin.ConsumerNames(surface.stream) {
			if strings.HasPrefix(name, "private_probe_") {
				probes = append(probes, name)
			}
		}
		verdict.Assert(t, "no-probe-consumers/"+surface.id, len(probes) == 0, map[string]any{"stream": surface.stream, "probe_consumers": probes})
	}
}

func privateSubscribeVerdicts(t *testing.T, clients []*privateClient, admin map[string]*privateWatch, stored *nats.RawStreamMsg, verdict *Verdict, evidence *privateEvidence) {
	t.Helper()
	// The positive controls use real receiver object writes, delivery publishes
	// and both programs' replies, never a synthetic message to a guessed inbox.
	for _, id := range []string{"deliveries", "bodies", "receiver-replies", "processor-replies"} {
		seen := testwait.Holds(waitBound(t, 10*time.Second), 20*time.Millisecond, func() bool { return admin[id].countNow() > 0 })
		verdict.Assert(t, "provisioning-subscribes-real-traffic/"+id, seen, admin[id].snapshot())
	}
	for _, client := range clients {
		privateFlush(t, client.nc)
		for _, carrier := range privateCarriers() {
			watch := client.watches[carrier.id]
			refused := testwait.Holds(waitBound(t, 5*time.Second), 10*time.Millisecond, func() bool { return client.refusal("Subscription to", carrier.subject) != "" })
			observed := map[string]any{"credential": client.kind, "subject": carrier.subject, "surface": carrier.id, "server_refusal": client.refusal("Subscription to", carrier.subject), "received": watch.snapshot(), "provisioning_received": admin[carrier.id].snapshot()}
			if carrier.id == "deliveries" {
				// The overbroad-session-subscribe application patch makes this
				// true by reading the exact receiver-stored receipt, not merely
				// by causing a missing-permission-error timeout.
				observed["protected_read_succeeded"] = watch.readStored(stored)
			}
			verdict.Assert(t, "subscribe-refused/"+client.kind+"/"+carrier.id, refused && watch.countNow() == 0, observed)
			evidence.Subscriptions = append(evidence.Subscriptions, observed)
		}
	}
}
