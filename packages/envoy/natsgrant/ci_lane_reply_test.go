//go:build unix

package natsgrant_test

import (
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

// Only the webhook listener's user writes the CI lane; no session on a host and not Dispatch
// (dispatch://INFRA-3663/artifact/plan-md, "GitHub events and recovery", item 2, and "Recovery
// checks"). A host's shared user, which every session on the host holds, and Dispatch's user are
// each refused a direct publish on notifications.ci.>, but each still has ENVOY_CI_EVENTS store a
// body it chose: it writes the body under a key of a bucket its grant writes, then direct-gets that
// key with a CI subject as the request's reply subject, and the server publishes the stored body on
// that subject, which the stream captures. A JetStream API request sent with a CI reply subject is
// stored the same way. The stream must hold the webhook listener's message alone.
func TestNoUserButTheWebhookListenerHasAMessageStoredOnTheCILaneThroughAReplySubject(t *testing.T) {
	t.Parallel()
	type user struct {
		role         string
		grant        natsgrant.Permissions
		seed, public string
	}
	users := []*user{
		{role: "host", grant: natsgrant.Host("box-a")},
		{role: "dispatch", grant: natsgrant.Dispatch("example-dispatch")},
	}
	hookSeed, hookPublic := testnats.User(t)
	granted := []testnats.GrantedUser{{Public: hookPublic, Grant: streamNamesServerGrant(natsgrant.WebhookListenerHost("hub"))}}
	for _, u := range users {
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
			config.Replicas, config.MaxBytes = 1, 1<<20
			if _, err := js.AddStream(&config); err != nil {
				t.Fatalf("make %s: %v", topology.CIEventsStream, err)
			}
		}
	}
	// A bucket both grants write (bus.ListenerBuckets) and direct-get.
	bucket := bus.InterestBucket
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatalf("make the bucket %s: %v", bucket, err)
	}
	for _, u := range users {
		conn, _ := streamNamesConnection(t, server.URL(), u.seed, u.role)
		key := "forged-" + u.role
		forged := `{"source":"github","topic":"notifications.ci.acme.widgets.workflow_job","dedupe_key":"github.forged","payload":"{\"action\":\"completed\",\"workflow_job\":{\"status\":\"completed\",\"conclusion\":\"success\"},\"by\":\"` + u.role + `\"}"}`
		if err := conn.Publish("$KV."+bucket+"."+key, []byte(forged)); err != nil {
			t.Fatalf("%s: write the key %s: %v", u.role, key, err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", u.role, err)
		}
		testwait.Until(t, u.role+"'s key to be stored", func() (string, bool) {
			entry, err := kv.Get(key)
			if err != nil {
				return err.Error(), false
			}
			return string(entry.Value()), string(entry.Value()) == forged
		})
		forgedSubject := contracts.GithubCISubject("acme", "forged-"+u.role, contracts.GithubWorkflowJob)
		if err := conn.PublishRequest("$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key, forgedSubject, nil); err != nil {
			t.Fatalf("%s: direct get with a CI reply subject: %v", u.role, err)
		}
		infoSubject := contracts.GithubCISubject("acme", "info-"+u.role, contracts.GithubWorkflowJob)
		if err := conn.PublishRequest("$JS.API.INFO", infoSubject, nil); err != nil {
			t.Fatalf("%s: JetStream info with a CI reply subject: %v", u.role, err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", u.role, err)
		}
	}

	// The webhook listener's own message, which the stream stores and acknowledges.
	hook, _ := streamNamesConnection(t, server.URL(), hookSeed, "webhook listener")
	hookSubject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	msg := natsgo.NewMsg(hookSubject)
	msg.Header.Set(natsgo.ExpectedStreamHdr, topology.CIEventsStream)
	msg.Data = []byte(`{"from":"webhook listener"}`)
	if _, err := hook.RequestMsgWithContext(testnats.Context(t), msg); err != nil {
		t.Fatalf("webhook listener: publish %s: %v", hookSubject, err)
	}
	// A message one of the requests above had stored arrives within milliseconds; the second
	// bounds the read of an absence.
	time.Sleep(time.Second)
	info, err := js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		t.Fatalf("read %s: %v", topology.CIEventsStream, err)
	}
	var subjects []string
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		stored, err := js.GetMsg(topology.CIEventsStream, seq)
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, topology.CIEventsStream, err)
		}
		subjects = append(subjects, stored.Subject)
		if stored.Subject != hookSubject {
			t.Errorf("%s stored message %d on %s, put there by another user than the webhook listener's: %.200s", topology.CIEventsStream, seq, stored.Subject, stored.Data)
		}
	}
	if len(subjects) != 1 {
		t.Errorf("%s holds %d messages on %v, want the webhook listener's one", topology.CIEventsStream, len(subjects), subjects)
	}
}
