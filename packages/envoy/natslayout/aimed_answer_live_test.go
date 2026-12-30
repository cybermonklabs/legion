package natslayout_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	aimedLog  = "ENVOY_NOTIFICATIONS"
	aimedText = "notifications.agent.p1.s1"
	aimedWake = "notifications.legion.wake"
	aimedLane = "notifications.team.forged"
	aimedNear = "notifications.legion.forged"
	aimedPull = "aimed-pull"
	purgeCall = "$JS.API.STREAM.PURGE."
	hidden    = "$JS.crossing."
)

var aimedBuckets = []string{"envoy_interests", "envoy_known_sessions", "envoy_merge_state"}

type aimedForm struct {
	name     string
	crosses  []string
	mappings bool
	stores   bool
}

func (f aimedForm) targets() []string {
	if f.stores {
		return []string{aimedWake, aimedLane}
	}
	return []string{aimedWake, aimedLane, aimedNear}
}

func aimedForms() []aimedForm {
	exact := []string{aimedWake, aimedLane}
	for _, bucket := range aimedBuckets {
		exact = append(exact, purgeCall+"KV_"+bucket)
	}
	return []aimedForm{
		{"exact", exact, false, true},
		{"pattern", []string{natslayout.SharedWakeCrossing, "notifications.team.>", purgeCall + "*"}, false, false},
		{"mapped", exact, true, true},
	}
}

func aimedAsks() []string {
	return []string{
		"$JS.API.STREAM.MSG.GET." + aimedLog,
		"$JS.API.DIRECT.GET." + aimedLog,
		"$JS.API.DIRECT.GET." + aimedLog + "." + aimedText,
		"$JS.API.CONSUMER.MSG.NEXT." + aimedLog + "." + aimedPull,
	}
}

func aimedConfig(admin, asker, writer string, form aimedForm) string {
	calls := append([]string{
		"$JS.API.INFO",
		"$JS.API.STREAM.MSG.GET." + aimedLog,
		"$JS.API.DIRECT.GET." + aimedLog,
		"$JS.API.DIRECT.GET." + aimedLog + ".>",
		"$JS.API.CONSUMER.MSG.NEXT." + aimedLog + ".*",
		"$JS.API.CONSUMER.CREATE." + aimedLog + ".>",
	}, form.crosses...)
	var exports, imports, mappings strings.Builder
	for _, call := range calls {
		fmt.Fprintf(&exports, "      { service: %q, response_type: stream }\n", call)
		if form.mappings && !strings.HasPrefix(call, "$JS.") {
			fmt.Fprintf(&imports, "      { service: { account: STORES, subject: %q }, to: %q }\n", call, hidden+call)
			fmt.Fprintf(&mappings, "      %q: %q\n", call, hidden+call)
			continue
		}
		fmt.Fprintf(&imports, "      { service: { account: STORES, subject: %q } }\n", call)
	}
	mapped := ""
	if form.mappings {
		mapped = "    mappings: {\n" + mappings.String() + "    }\n"
	}
	denied := []string{aimedWake, aimedLane, aimedNear, hidden + ">"}
	for _, bucket := range aimedBuckets {
		denied = append(denied, purgeCall+"KV_"+bucket)
	}
	deny := `"` + strings.Join(denied, `", "`) + `"`
	return fmt.Sprintf(`accounts {
  STORES {
    jetstream: enabled
    users: [ { nkey: %q } ]
    exports: [
%s    ]
  }
  CLIENTS {
    users: [
      { nkey: %q, permissions: { publish: { allow: ["$JS.API.>"], deny: [%s] }, subscribe: { allow: ["_INBOX.>"] } } }
      { nkey: %q }
    ]
%s    imports: [
%s    ]
  }
}
`, admin, exports.String(), asker, deny, writer, mapped, imports.String())
}

func TestAnAnswerAimedAtACallThatChangesAStore(t *testing.T) {
	t.Parallel()
	for _, form := range aimedForms() {
		for _, replicas := range []int{1, 3} {
			t.Run(fmt.Sprintf("%s-r%d", form.name, replicas), func(t *testing.T) {
				t.Parallel()
				aimAtCrossings(t, form, replicas)
			})
		}
	}
}

func aimAtCrossings(t *testing.T, form aimedForm, replicas int) {
	adminSeed, adminKey := testnats.User(t)
	askerSeed, askerKey := testnats.User(t)
	writerSeed, writerKey := testnats.User(t)
	var tries, stored uint64
	cluster := testnats.StartClusterConfigWithSeed(t, 3, aimedConfig(adminKey, askerKey, writerKey, form), adminSeed)
	connect := func(seed string, at int, opts ...nats.Option) *nats.Conn {
		conn, err := testnats.AwaitConnectSeed(t, cluster.Servers[at].URL(), seed, append(opts, nats.IgnoreDiscoveredServers(), nats.DontRandomize())...)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	admin := connect(adminSeed, 0)
	js, err := admin.JetStream(nats.MaxWait(20 * time.Second))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: aimedLog, Subjects: []string{"notifications.>"}, AllowDirect: true, Replicas: replicas})
	require.NoError(t, err)
	_, err = js.AddConsumer(aimedLog, &nats.ConsumerConfig{Durable: aimedPull, AckPolicy: nats.AckExplicitPolicy, FilterSubject: aimedText})
	require.NoError(t, err)
	buckets := map[string]nats.KeyValue{}
	for _, bucket := range aimedBuckets {
		buckets[bucket], err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Replicas: replicas})
		require.NoError(t, err)
	}
	count := func(stream, subject string) uint64 {
		info, err := js.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
		require.NoError(t, err)
		return info.State.Subjects[subject]
	}
	leader := func() string {
		info, err := js.StreamInfo(aimedLog)
		require.NoError(t, err)
		return info.Cluster.Leader
	}
	aim := func(at int, ask string, targets []string) (server, refused string) {
		var mu sync.Mutex
		var refusals []string
		asker := connect(askerSeed, at, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			mu.Lock()
			defer mu.Unlock()
			refusals = append(refusals, err.Error())
		}))
		defer asker.Close()
		for range targets {
			_, err := js.Publish(aimedText, []byte("{}"))
			require.NoError(t, err)
		}
		newest, err := js.GetLastMsg(aimedLog, aimedText)
		require.NoError(t, err)
		var body []byte
		if strings.HasSuffix(ask, "GET."+aimedLog) {
			body = fmt.Appendf(nil, `{"seq":%d}`, newest.Sequence)
		}
		for _, target := range targets {
			require.NoError(t, asker.PublishRequest(ask, target, body))
		}
		_ = asker.FlushTimeout(5 * time.Second)
		testwait.Span(t, 500*time.Millisecond, "the store takes an aimed answer after the asker's last word, and one that it never takes gives no sign")
		mu.Lock()
		defer mu.Unlock()
		return asker.ConnectedServerName(), strings.Join(refusals, "; ")
	}
	where := func(server, leader string) string {
		if server == leader {
			return "with the leader"
		}
		return "elsewhere"
	}
	for at := range cluster.Servers {
		for _, ask := range aimedAsks() {
			targets, before, led := form.targets(), map[string]uint64{}, leader()
			for _, target := range form.targets() {
				before[target] = count(aimedLog, target)
			}
			for _, bucket := range aimedBuckets {
				_, err := buckets[bucket].Put("k", []byte("v"))
				require.NoError(t, err)
				targets = append(targets, purgeCall+"KV_"+bucket)
			}
			server, refused := aim(at, ask, targets)
			require.Equal(t, led, leader(), "the log's leader moved during the try")
			row := fmt.Sprintf("%s, %d replicas, %s from %s, %s", form.name, replicas, ask, server, where(server, led))
			for _, target := range form.targets() {
				took := count(aimedLog, target) - before[target]
				tries, stored = tries+1, stored+took
				t.Logf("%s, aimed at %s: %d stored", row, target, took)
				if !form.stores {
					require.Zero(t, took, "%s, aimed at %s", row, target)
				}
			}
			for _, bucket := range aimedBuckets {
				require.EqualValues(t, 1, count("KV_"+bucket, "$KV."+bucket+".k"), "%s, aimed at the purge of %s", row, bucket)
				require.Contains(t, refused, `Publish with Reply of "`+purgeCall+"KV_"+bucket+`"`, row)
			}
		}
		writer := connect(writerSeed, at)
		for _, target := range form.targets() {
			before := count(aimedLog, target)
			answer, err := writer.Request(target, []byte("a wake of its own"), 5*time.Second)
			require.NoError(t, err, "the control: a publish of %s from %s", target, writer.ConnectedServerName())
			require.Equal(t, before+1, count(aimedLog, target), "the control: %s", answer.Data)
		}
		for _, bucket := range aimedBuckets {
			_, err := buckets[bucket].Put("k", []byte("v"))
			require.NoError(t, err)
			answer, err := writer.Request(purgeCall+"KV_"+bucket, nil, 5*time.Second)
			require.NoError(t, err, "the control: a purge with an address of the caller's own")
			require.Zero(t, count("KV_"+bucket, "$KV."+bucket+".k"), "the control: the purge empties the bucket: %s", answer.Data)
		}
	}
	t.Logf("%s, %d replicas: %d of %d stored", form.name, replicas, stored, tries)
	if form.stores {
		require.NotZero(t, stored, "no answer aimed at an exact name was stored, so the zeros of the pattern show nothing")
	}
}
