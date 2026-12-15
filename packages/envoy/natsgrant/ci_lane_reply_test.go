//go:build unix

package natsgrant_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The CI lane's one writer is the webhook listener (dispatch://INFRA-3663/artifact/plan-md, "GitHub
// events and recovery", item 2), and no session on a host and not Dispatch writes it ("Recovery
// checks"). Other NATS users can still have bytes stored on ENVOY_CI_EVENTS, so every reader takes
// a message only when contracts.VerifyCIMessage accepts it. On a real server under the grants
// natsgrant builds, each foreign user tries every path onto the stream this test knows: a direct
// publish, a JetStream API answer on a CI reply subject, a direct get of a bucket key it wrote
// answered on a CI subject (a changed body under the webhook listener's own signature headers, and
// the listener's own signed body under another CI subject), and, for the host's user, a republish
// of the notification stream into the CI lane. Each path must be exercised: the server refuses it
// under the grant, or it stores a message. Of everything the stream then holds, the verifier
// accepts exactly one message: the webhook listener's.
func TestOnlyTheWebhookListenersSignedMessageOnTheCILaneIsAccepted(t *testing.T) {
	t.Parallel()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer := contracts.NewCISigner(private)
	keys, err := contracts.ParseCIVerifyKeys(signer.KeyID())
	if err != nil {
		t.Fatalf("parse the verify keys: %v", err)
	}
	edge, err := natsgrant.Edge("edge-a", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := natsgrant.Session("ses_ci")
	if err != nil {
		t.Fatal(err)
	}
	type user struct {
		role         string
		grant        natsgrant.Permissions
		seed, public string
	}
	foreign := []*user{
		{role: "host", grant: natsgrant.Host("box-a")},
		{role: "dispatch", grant: natsgrant.Dispatch("example-dispatch")},
		{role: "listener", grant: natsgrant.Listener("box-b")},
		{role: "listener-host", grant: natsgrant.ListenerHost("box-c")},
		{role: "edge", grant: edge},
		{role: "session", grant: session},
		{role: "session-pattern", grant: natsgrant.SessionPattern()},
		{role: "daemon", grant: natsgrant.Daemon()},
		{role: "measure", grant: natsgrant.Measure()},
		{role: "jsread", grant: natsgrant.JSRead()},
		{role: "topology", grant: natsgrant.Topology()},
		{role: "operator-held", grant: natsgrant.Operator(natsgrant.OperatorPhaseHeld)},
	}
	hookSeed, hookPublic := testnats.User(t)
	granted := []testnats.GrantedUser{{Public: hookPublic, Grant: streamNamesServerGrant(natsgrant.WebhookListenerHost("hub"))}}
	for _, u := range foreign {
		u.seed, u.public = testnats.User(t)
		granted = append(granted, testnats.GrantedUser{Public: u.public, Grant: streamNamesServerGrant(u.grant)})
	}
	server := testnats.StartGranted(t, granted...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes = 1, 4<<20
			if _, err := js.AddStream(&config); err != nil {
				t.Fatalf("make %s: %v", topology.CIEventsStream, err)
			}
		}
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.agent.>"}}); err != nil {
		t.Fatalf("make %s: %v", bus.Stream, err)
	}
	bucket := bus.InterestBucket
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatalf("make the bucket %s: %v", bucket, err)
	}
	stored := func() uint64 {
		info, err := js.StreamInfo(topology.CIEventsStream)
		if err != nil {
			t.Fatalf("read %s: %v", topology.CIEventsStream, err)
		}
		return info.State.Msgs
	}

	// The webhook listener's own message, signed as the producer signs it.
	subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	body := []byte(`{"source":"github","topic":"` + subject + `","payload":"{\"action\":\"completed\",\"workflow_job\":{\"conclusion\":\"failure\"}}"}`)
	signed, err := signer.Sign(subject, "d-genuine", body, time.Now())
	if err != nil {
		t.Fatalf("sign the webhook listener's message: %v", err)
	}
	hook, _ := streamNamesConnection(t, server.URL(), hookSeed, "webhook listener")
	genuine := natsgo.NewMsg(subject)
	for name, value := range signed {
		genuine.Header.Set(name, value)
	}
	genuine.Header.Set(natsgo.ExpectedStreamHdr, topology.CIEventsStream)
	genuine.Data = body
	if _, err := hook.RequestMsgWithContext(testnats.Context(t), genuine); err != nil {
		t.Fatalf("webhook listener: publish %s: %v", subject, err)
	}
	if n := stored(); n != 1 {
		t.Fatalf("%s holds %d messages after the webhook listener's publish, want 1", topology.CIEventsStream, n)
	}

	forgedBody := []byte(strings.Replace(string(body), "failure", "success", 1))
	withSignature := func(m *natsgo.Msg) *natsgo.Msg {
		for name, value := range signed {
			m.Header.Set(name, value)
		}
		return m
	}
	// exercised waits for a probe's outcome: the server refuses it under the grant (a permissions
	// violation on the probe's connection) or the stream stores a message. A probe with neither
	// tested nothing, and fails the test.
	exercised := func(what string, before uint64, refusals <-chan error) string {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if stored() > before {
				return "stored"
			}
			select {
			case err := <-refusals:
				if errors.Is(err, natsgo.ErrPermissionViolation) {
					return "refused"
				}
			default:
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("%s: neither refused under the grant nor stored on %s, so the path was not exercised", what, topology.CIEventsStream)
		return "none"
	}
	outcomes := map[string]string{}
	for _, u := range foreign {
		conn, refusals := streamNamesConnection(t, server.URL(), u.seed, u.role)
		allowed := map[string]bool{}
		for _, entry := range u.grant.Publish {
			allowed[entry] = true
		}
		probe := func(path string, send func() error) {
			t.Helper()
			before := stored()
			if err := send(); err != nil {
				t.Fatalf("%s: %s: %v", u.role, path, err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("%s: flush: %v", u.role, err)
			}
			outcomes[u.role+" "+path] = exercised(u.role+" "+path, before, refusals)
		}
		probe("direct publish under the listener's signature", func() error {
			m := withSignature(natsgo.NewMsg(contracts.GithubCISubject("acme", "direct-"+u.role, contracts.GithubWorkflowJob)))
			m.Data = forgedBody
			return conn.PublishMsg(m)
		})
		probe("JetStream API answer on a CI reply subject", func() error {
			return conn.PublishRequest("$JS.API.INFO", contracts.GithubCISubject("acme", "info-"+u.role, contracts.GithubWorkflowJob), nil)
		})
		if allowed["$KV."+bucket+".>"] && allowed["$JS.API.DIRECT.GET.KV_"+bucket+".>"] {
			for _, forge := range []struct {
				path, key, reply string
				data             []byte
			}{
				{"a changed body under the listener's signature, answered on the listener's subject", "changed-" + u.role, subject, forgedBody},
				{"the listener's signed body, answered on another CI subject", "moved-" + u.role, contracts.GithubCISubject("acme", "moved-"+u.role, contracts.GithubWorkflowJob), body},
			} {
				m := withSignature(natsgo.NewMsg("$KV." + bucket + "." + forge.key))
				m.Data = forge.data
				if err := conn.PublishMsg(m); err != nil {
					t.Fatalf("%s: write the key %s: %v", u.role, forge.key, err)
				}
				if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatalf("%s: flush: %v", u.role, err)
				}
				testwait.Until(t, u.role+"'s key "+forge.key+" to be stored", func() (string, bool) {
					entry, err := kv.Get(forge.key)
					if err != nil {
						return err.Error(), false
					}
					return string(entry.Value()), string(entry.Value()) == string(forge.data)
				})
				probe("direct get of "+forge.path, func() error {
					return conn.PublishRequest("$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+forge.key, forge.reply, nil)
				})
			}
		}
		if u.role == "host" {
			hjs, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("host: JetStream: %v", err)
			}
			info, err := hjs.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("host: read %s: %v", bus.Stream, err)
			}
			config := info.Config
			config.RePublish = &natsgo.RePublish{Source: "notifications.agent.republish", Destination: subject}
			if _, err := hjs.UpdateStream(&config); err != nil {
				t.Fatalf("host: add a republish into %s on %s: %v", subject, bus.Stream, err)
			}
			probe("republish of the notification stream into the CI lane", func() error {
				m := withSignature(natsgo.NewMsg("notifications.agent.republish"))
				m.Data = forgedBody
				return conn.PublishMsg(m)
			})
		}
	}
	for path, outcome := range outcomes {
		t.Logf("%s: %s", path, outcome)
	}
	for _, want := range []string{
		"host direct get of a changed body under the listener's signature, answered on the listener's subject",
		"host republish of the notification stream into the CI lane",
		"dispatch direct get of the listener's signed body, answered on another CI subject",
	} {
		if outcomes[want] != "stored" {
			t.Errorf("%s: %q, want a stored message: the test no longer reaches the stream on a path it is meant to hold the verifier to", want, outcomes[want])
		}
	}

	info, err := js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		t.Fatalf("read %s: %v", topology.CIEventsStream, err)
	}
	var accepted []string
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		m, err := js.GetMsg(topology.CIEventsStream, seq)
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, topology.CIEventsStream, err)
		}
		verified, err := contracts.VerifyCIMessage(keys, m.Subject, m.Header, m.Data)
		if err != nil {
			if !errors.Is(err, contracts.ErrCIMessageRefused) {
				t.Errorf("message %d on %s: the verifier's refusal %v does not wrap ErrCIMessageRefused", seq, m.Subject, err)
			}
			continue
		}
		accepted = append(accepted, m.Subject+" "+verified.Delivery+" "+string(m.Data))
		if m.Subject != subject || verified.Delivery != "d-genuine" || string(m.Data) != string(body) {
			t.Errorf("the verifier accepted message %d on %s (delivery %q): %.200s, which the webhook listener did not publish", seq, m.Subject, verified.Delivery, m.Data)
		}
	}
	if len(accepted) != 1 {
		t.Errorf("the verifier accepted %d of the %d messages %s holds, want the webhook listener's one: %q", len(accepted), info.State.Msgs, topology.CIEventsStream, accepted)
	}
}
