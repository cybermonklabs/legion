package natslayout_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	aimedLog  = "ENVOY_NOTIFICATIONS"
	aimedWake = "notifications.legion.wake"
	aimedPull = "aimed-pull"
	aimedText = "notifications.agent.p1.s1"
	purgeCall = "$JS.API.STREAM.PURGE."
)

var aimedBuckets = []string{"envoy_interests", "envoy_known_sessions", "envoy_merge_state"}

func aimedAsks() []string {
	return []string{
		"$JS.API.STREAM.MSG.GET." + aimedLog,
		"$JS.API.DIRECT.GET." + aimedLog,
		"$JS.API.DIRECT.GET." + aimedLog + "." + aimedText,
		"$JS.API.CONSUMER.MSG.NEXT." + aimedLog + "." + aimedPull,
	}
}

func aimedConfig(admin, asker, purger string, changing []string) string {
	calls := append([]string{
		"$JS.API.INFO",
		"$JS.API.STREAM.MSG.GET." + aimedLog,
		"$JS.API.DIRECT.GET." + aimedLog,
		"$JS.API.DIRECT.GET." + aimedLog + ".>",
		"$JS.API.CONSUMER.MSG.NEXT." + aimedLog + ".*",
		"$JS.API.CONSUMER.CREATE." + aimedLog + ".>",
	}, changing...)
	var exports, imports strings.Builder
	for _, call := range calls {
		fmt.Fprintf(&exports, "      { service: %q, response_type: stream }\n", call)
		fmt.Fprintf(&imports, "      { service: { account: STORES, subject: %q } }\n", call)
	}
	denied := []string{aimedWake}
	for _, bucket := range aimedBuckets {
		denied = append(denied, purgeCall+"KV_"+bucket)
	}
	deny, _ := json.Marshal(denied)
	return fmt.Sprintf(`accounts {
  STORES {
    jetstream: enabled
    users: [ { nkey: %q } ]
    exports: [
%s    ]
  }
  CLIENTS {
    users: [
      { nkey: %q, permissions: { publish: { allow: ["$JS.API.>"], deny: %s }, subscribe: { allow: ["_INBOX.>"] } } }
      { nkey: %q }
    ]
    imports: [
%s    ]
  }
}
`, admin, exports.String(), asker, deny, purger, imports.String())
}

func TestAnAnswerAimedAtACallThatChangesAStore(t *testing.T) {
	t.Parallel()
	exact := []string{aimedWake}
	for _, bucket := range aimedBuckets {
		exact = append(exact, purgeCall+"KV_"+bucket)
	}
	for _, crossing := range []struct {
		name     string
		changing []string
	}{
		{"exact", exact},
		{"pattern", []string{"notifications.legion.*", purgeCall + "*"}},
	} {
		t.Run(crossing.name, func(t *testing.T) {
			t.Parallel()
			adminSeed, adminKey := testnats.User(t)
			askerSeed, askerKey := testnats.User(t)
			purgerSeed, purgerKey := testnats.User(t)
			_, url := testnats.StartConfig(t, aimedConfig(adminKey, askerKey, purgerKey, crossing.changing), []string{"-js"}, false, testnats.AwaitSeed(adminSeed))
			connect := func(seed string, opts ...nats.Option) *nats.Conn {
				conn, err := testnats.AwaitConnectSeed(t, url, seed, opts...)
				require.NoError(t, err)
				t.Cleanup(conn.Close)
				return conn
			}
			admin, purger := connect(adminSeed), connect(purgerSeed)
			js, err := admin.JetStream()
			require.NoError(t, err)
			_, err = js.AddStream(&nats.StreamConfig{Name: aimedLog, Subjects: []string{"notifications.>"}, AllowDirect: true})
			require.NoError(t, err)
			_, err = js.AddConsumer(aimedLog, &nats.ConsumerConfig{Durable: aimedPull, AckPolicy: nats.AckExplicitPolicy, FilterSubject: aimedText})
			require.NoError(t, err)
			buckets := map[string]nats.KeyValue{}
			for _, bucket := range aimedBuckets {
				buckets[bucket], err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket})
				require.NoError(t, err)
			}
			count := func(stream, subject string) uint64 {
				info, err := js.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
				require.NoError(t, err)
				return info.State.Subjects[subject]
			}
			aim := func(ask, target string) string {
				var mu sync.Mutex
				var refused []string
				asker := connect(askerSeed, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
					mu.Lock()
					defer mu.Unlock()
					refused = append(refused, err.Error())
				}))
				defer asker.Close()
				_, err := js.Publish(aimedText, []byte("{}"))
				require.NoError(t, err)
				newest, err := js.GetLastMsg(aimedLog, aimedText)
				require.NoError(t, err)
				var body []byte
				if strings.HasSuffix(ask, "GET."+aimedLog) {
					body = fmt.Appendf(nil, `{"seq":%d}`, newest.Sequence)
				}
				require.NoError(t, asker.PublishRequest(ask, target, body))
				_ = asker.FlushTimeout(5 * time.Second)
				time.Sleep(400 * time.Millisecond)
				mu.Lock()
				defer mu.Unlock()
				return strings.Join(refused, "; ")
			}
			for _, ask := range aimedAsks() {
				wakes := count(aimedLog, aimedWake)
				refused := aim(ask, aimedWake)
				t.Logf("%s | %s | answer aimed at %s | stored %d | %s", crossing.name, ask, aimedWake, count(aimedLog, aimedWake)-wakes, refused)
				for _, bucket := range aimedBuckets {
					_, err := buckets[bucket].Put("k", []byte("v"))
					require.NoError(t, err)
					target, key := purgeCall+"KV_"+bucket, "$KV."+bucket+".k"
					refused := aim(ask, target)
					t.Logf("%s | %s | answer aimed at %s | keys left %d of 1 | %s", crossing.name, ask, target, count("KV_"+bucket, key), refused)
				}
			}
			for _, bucket := range aimedBuckets {
				target := purgeCall + "KV_" + bucket
				_, err := buckets[bucket].Put("k", []byte("v"))
				require.NoError(t, err)
				create := fmt.Sprintf(`{"stream_name":%q,"config":{"name":"aimed-%s","deliver_subject":%q,"ack_policy":"none","deliver_policy":"all","filter_subject":%q}}`, aimedLog, bucket, target, aimedText)
				answer, err := purger.Request("$JS.API.CONSUMER.CREATE."+aimedLog+".aimed-"+bucket+"."+aimedText, []byte(create), 5*time.Second)
				require.NoError(t, err)
				time.Sleep(400 * time.Millisecond)
				t.Logf("%s | a push reader that delivers to %s | keys left %d of 1 | %s", crossing.name, target, count("KV_"+bucket, "$KV."+bucket+".k"), answer.Data)

				_, err = buckets[bucket].Put("k", []byte("v"))
				require.NoError(t, err)
				answer, err = purger.Request(target, nil, 5*time.Second)
				require.NoError(t, err, "the control: a purge with an address of the caller's own")
				require.Zero(t, count("KV_"+bucket, "$KV."+bucket+".k"), "the control: %s empties the bucket: %s", target, answer.Data)
			}
		})
	}
}
