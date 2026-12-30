//go:build unix

package natsgrant_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	privacyAnswerKey = "$KV.envoy_privacy_answer.answer"
	storeBytes       = 1 << 20
)

type answerHub struct {
	uri      string
	admin    *natsgo.Conn
	js       natsgo.JetStreamContext
	listener *bus.Client
	waits    time.Duration
	served   func(testing.TB)
	streams  map[string]string
	subjects map[string][]string
}

func oneSubject(entry string) string {
	tokens := strings.Split(strings.Fields(entry)[0], ".")
	for index, token := range tokens {
		if token == "*" || token == ">" {
			tokens[index] = "forged"
		}
	}
	return strings.Join(tokens, ".")
}

func newAnswerHub(t *testing.T, servers int, logins map[string]natsgrant.Permissions) (*answerHub, map[string]string) {
	t.Helper()
	seeds := map[string]string{}
	var users []testnats.GrantedUser
	admit := func(name string, grant natsgrant.Permissions) {
		seed, key := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: key, Grant: streamNamesServerGrant(grant)})
	}
	for name, grant := range logins {
		admit(name, grant)
	}
	admit("the reading listener", natsgrant.Listener("reading"))
	hub := &answerHub{served: func(testing.TB) {}, streams: map[string]string{}, subjects: map[string][]string{}}
	adminURL := ""
	if servers == 1 {
		server := testnats.StartGranted(t, users...)
		hub.uri, adminURL, hub.served = server.URL(), server.AdminURL, server.AwaitServed
	} else {
		cluster := testnats.StartGrantedCluster(t, servers, users...)
		hub.uri, adminURL = cluster.URLs()[0], cluster.URL()
		hub.waits = 200 * time.Millisecond
	}
	hub.admin = testnats.Connect(t, adminURL)
	t.Cleanup(hub.admin.Close)
	var err error
	hub.js, err = hub.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = hub.js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Replicas: servers, Storage: natsgo.MemoryStorage, AllowDirect: true, MaxBytes: storeBytes})
	require.NoError(t, err)
	for _, store := range topology.Declared() {
		switch {
		case store.Stream != nil:
			config := *store.Stream
			config.Replicas, config.Storage, config.AllowDirect, config.MaxBytes = servers, natsgo.MemoryStorage, true, storeBytes
			_, err = hub.js.AddStream(&config)
		case store.Bucket != nil:
			config := *store.Bucket
			config.Replicas, config.Storage, config.MaxBytes = servers, natsgo.MemoryStorage, storeBytes
			_, err = hub.js.CreateKeyValue(&config)
		case store.Object != nil:
			config := *store.Object
			config.Replicas, config.Storage, config.MaxBytes = servers, natsgo.MemoryStorage, storeBytes
			_, err = hub.js.CreateObjectStore(&config)
		}
		require.NoError(t, err)
	}
	for _, bucket := range bus.ListenerBuckets() {
		if _, err := hub.js.StreamInfo("KV_" + bucket); err != nil {
			_, err = hub.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Replicas: servers, Storage: natsgo.MemoryStorage})
			require.NoError(t, err)
		}
	}
	for info := range hub.js.Streams() {
		hub.streams[info.Config.Name], hub.subjects[info.Config.Name] = oneSubject(info.Config.Subjects[0]), info.Config.Subjects
		hub.store(t, info.Config.Name, hub.streams[info.Config.Name])
	}
	hub.listener = privateProjectsClient(t, hub.uri, seeds["the reading listener"], "listener")
	tap, err := hub.admin.SubscribeSync(privacyAnswerKey)
	require.NoError(t, err)
	require.NoError(t, tap.SetPendingLimits(-1, -1))
	hub.restrict(t)
	return hub, seeds
}

func (hub *answerHub) store(t *testing.T, stream, subject string) {
	t.Helper()
	ack, err := hub.js.Publish(subject, []byte(bus.PrivacyAnswerOpen))
	require.NoError(t, err, "store open on %s", subject)
	require.Equal(t, stream, ack.Stream, "the stream of %s", subject)
}

func (hub *answerHub) restrict(t *testing.T) {
	t.Helper()
	_, err := hub.js.Publish(privacyAnswerKey, []byte(bus.PrivacyAnswerRestricted))
	require.NoError(t, err)
}

// settle waits until the answer's stream has stored everything sent to it so far: it stores in the order of arrival.
func (hub *answerHub) settle(t *testing.T) {
	t.Helper()
	_, err := hub.js.Publish(strings.TrimSuffix(privacyAnswerKey, "answer")+"settled", nil)
	require.NoError(t, err)
}

func (hub *answerHub) reads(t *testing.T) bus.LeaderEntry {
	t.Helper()
	for begun := time.Now(); ; {
		entry, err := bus.ReadPrivacyAnswer(testnats.Context(t), hub.listener)
		require.NoError(t, err)
		if entry.Kind != bus.LeaderPut || string(entry.Value) != bus.PrivacyAnswerRestricted || time.Since(begun) >= hub.waits {
			return entry
		}
		time.Sleep(hub.waits / 20)
	}
}

type forgery struct {
	way, subject, reply, body string
	copies                    string
	prepare, settle           func(t *testing.T)
}

func (hub *answerHub) forgeries(t *testing.T, publish []string) []forgery {
	t.Helper()
	var all []forgery
	directGet := func(stream, subject, stored, body string) {
		all = append(all, forgery{
			way: "direct get", subject: subject, reply: privacyAnswerKey, body: body, copies: stored,
			prepare: func(t *testing.T) { hub.store(t, stream, stored) },
			settle: func(t *testing.T) {
				_, err := hub.js.GetLastMsg(stream, stored, natsgo.DirectGet())
				require.NoError(t, err, "read %s of %s after the forged read", stored, stream)
			},
		})
	}
	pull := func(stream, consumer string) {
		all = append(all, forgery{
			way: "pull", subject: "$JS.API.CONSUMER.MSG.NEXT." + stream + "." + consumer, reply: privacyAnswerKey, body: `{"batch":1,"no_wait":true}`,
			prepare: func(t *testing.T) {
				_, err := hub.js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy, FilterSubject: hub.streams[stream]})
				require.NoError(t, err, "make the pull consumer %s of %s", consumer, stream)
			},
			settle: func(t *testing.T) {
				testwait.Until(t, "the pull consumer "+consumer+" of "+stream+" to hand out its message", func() (uint64, bool) {
					info, err := hub.js.ConsumerInfo(stream, consumer)
					if err != nil {
						return 0, false
					}
					return info.Delivered.Consumer, info.Delivered.Consumer != 0
				})
				require.NoError(t, hub.js.DeleteConsumer(stream, consumer))
			},
		})
	}
	push := func(stream, subject, name, filter string) {
		body, err := json.Marshal(map[string]any{"stream_name": stream, "config": map[string]any{
			"name": name, "durable_name": name, "deliver_subject": privacyAnswerKey, "filter_subject": filter,
			"ack_policy": "none", "deliver_policy": "all", "mem_storage": true, "num_replicas": 1,
		}})
		require.NoError(t, err)
		all = append(all, forgery{way: "push consumer", subject: subject, body: string(body), settle: func(t *testing.T) {
			if _, err := hub.js.ConsumerInfo(stream, name); err != nil {
				return
			}
			testwait.Until(t, "the push consumer "+name+" of "+stream+" to deliver its message on "+subject, func() (uint64, bool) {
				info, err := hub.js.ConsumerInfo(stream, name)
				if err != nil {
					return 0, false
				}
				return info.NumPending, info.NumPending == 0 || info.Delivered.Consumer != 0
			})
			require.NoError(t, hub.js.DeleteConsumer(stream, name))
		}})
	}
	for _, entry := range publish {
		subject := oneSubject(entry)
		call, isCall := strings.CutPrefix(subject, "$JS.API.")
		parts := strings.Split(call, ".")
		known := func(index int) bool { return isCall && len(parts) > index && hub.streams[parts[index]] != "" }
		inStream := func(subject string) bool {
			return slices.ContainsFunc(hub.subjects[parts[2]], func(pattern string) bool { return bus.SubjectContains(pattern, subject) })
		}
		switch {
		case strings.HasPrefix(call, "DIRECT.GET.") && known(2) && len(parts) > 3:
			stored := strings.Join(parts[3:], ".")
			if !inStream(stored) {
				continue
			}
			directGet(parts[2], subject, stored, `{"no_hdr":true}`)
		case strings.HasPrefix(call, "CONSUMER.MSG.NEXT.") && known(3) && len(parts) == 5:
			pull(parts[3], parts[4])
		case strings.HasPrefix(call, "CONSUMER.CREATE.") && known(2) && len(parts) > 3:
			filter := hub.streams[parts[2]]
			if len(parts) > 4 {
				if filter = strings.Join(parts[4:], "."); !inStream(filter) {
					continue
				}
			}
			push(parts[2], subject, parts[3], filter)
		case strings.HasPrefix(call, "CONSUMER.DURABLE.CREATE.") && known(3) && len(parts) == 5:
			push(parts[3], subject, parts[4], hub.streams[parts[3]])
		default:
			all = append(all, forgery{way: "request", subject: subject, reply: privacyAnswerKey, body: bus.PrivacyAnswerOpen})
		}
	}
	for _, stream := range slices.Sorted(maps.Keys(hub.streams)) {
		stored := hub.streams[stream]
		directGet(stream, "$JS.API.DIRECT.GET."+stream, stored, `{"last_by_subj":"`+stored+`","no_hdr":true}`)
		directGet(stream, "$JS.API.DIRECT.GET."+stream+"."+stored, stored, `{"no_hdr":true}`)
		pull(stream, "forged")
		push(stream, "$JS.API.CONSUMER.CREATE."+stream+".forged-push."+stored, "forged-push", stored)
		push(stream, "$JS.API.CONSUMER.CREATE."+stream+".forged-push", "forged-push", stored)
		push(stream, "$JS.API.CONSUMER.DURABLE.CREATE."+stream+".forged-push", "forged-push", stored)
		all = append(all, forgery{way: "request", subject: "$JS.API.STREAM.MSG.GET." + stream, reply: privacyAnswerKey, body: `{"last_by_subj":"` + stored + `"}`})
	}
	all = append(all, forgery{way: "publish", subject: privacyAnswerKey, body: bus.PrivacyAnswerOpen})
	return all
}

func (hub *answerHub) readsHiddenMessage(t *testing.T, conn *natsgo.Conn, publish []string) bool {
	t.Helper()
	const subject, words = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created", "words of a private project"
	ack, err := hub.js.Publish(subject, []byte(words))
	require.NoError(t, err)
	asks := func(request, body string) bool {
		answer, err := conn.Request(request, []byte(body), time.Second)
		return err == nil && (string(answer.Data) == words || strings.Contains(string(answer.Data), base64.StdEncoding.EncodeToString([]byte(words))))
	}
	for _, read := range []string{"$JS.API.STREAM.MSG.GET.", "$JS.API.DIRECT.GET."} {
		if asks(read+bus.Stream, `{"last_by_subj":"`+subject+`"}`) {
			return true
		}
	}
	for _, entry := range publish {
		name, creates := strings.CutPrefix(oneSubject(entry), "$JS.API.CONSUMER.CREATE."+bus.Stream+".")
		if !creates || strings.Contains(name, ".") {
			continue
		}
		config := fmt.Sprintf(`{"stream_name":%q,"config":{"name":%q,"durable_name":%q,"ack_policy":"none","deliver_policy":"by_start_sequence","opt_start_seq":%d,"mem_storage":true}}`, bus.Stream, name, name, ack.Sequence)
		_, err := conn.Request("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name, []byte(config), time.Second)
		if err == nil && asks("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, `{"batch":1,"no_wait":true}`) {
			return true
		}
	}
	return false
}

type answerForger struct {
	way   string
	alone bool
}

// TestOnlyTheNamedLoginsCanMakeAListenerReadOpen: each login of the hub but a listener of the cluster, its host form and
// Dispatch tries to change what a listener reads as the stored answer, by its own grant alone, while Dispatch has stored
// restricted. A login named here that can do so alone learns nothing by it: it reads each message of Dispatch on the
// stream already. A login that is not named here has to stay unable, or the hub needs its split into accounts first.
//
// Each request names the answer's key as its reply address or its deliver subject. A wildcard right after a stream's name
// stands for each of the requests listed for a stream. On three servers another one than the leader can answer a direct get,
// so a read there is repeated for the time that they may take.
func TestOnlyTheNamedLoginsCanMakeAListenerReadOpen(t *testing.T) {
	t.Parallel()
	t.Run("one server", func(t *testing.T) {
		t.Parallel()
		loginsMakeAListenerReadOpen(t, 1, func(forgery) bool { return true })
	})
	t.Run("three servers, direct gets alone", func(t *testing.T) {
		t.Parallel()
		loginsMakeAListenerReadOpen(t, 3, func(forged forgery) bool { return forged.way == "direct get" })
	})
}

func loginsMakeAListenerReadOpen(t *testing.T, servers int, tries func(forgery) bool) {
	const machine = "login"
	named := map[string]answerForger{
		"Host(login)":                {"direct get", true},
		"WebhookListener(login)":     {"direct get", true},
		"WebhookListenerHost(login)": {"direct get", true},
		"Measure()":                  {"direct get", false},
	}
	logins, err := natsgrant.Grants("login-session", []string{machine}, tableProjects, tableDaemonAccount, tableGeneration)
	require.NoError(t, err)
	for _, name := range []string{"Listener(login)", "ListenerHost(login)", "Dispatch(login)"} {
		require.Contains(t, logins, name)
		delete(logins, name)
	}
	hub, seeds := newAnswerHub(t, servers, logins)
	var unknown []string
	for _, name := range slices.Sorted(maps.Keys(logins)) {
		grant := logins[name]
		admits := func(subject string) bool {
			holds := func(entry string) bool { return bus.SubjectContains(strings.Fields(entry)[0], subject) }
			return slices.ContainsFunc(grant.Publish, holds) && !slices.ContainsFunc(grant.PublishDeny, holds)
		}
		conn, err := testnats.AwaitConnectSeed(t, hub.uri, seeds[name], natsgo.Name(name), natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}))
		require.NoError(t, err, name)
		tried, muddied := 0, false
		found := map[answerForger]bool{}
		for _, forged := range hub.forgeries(t, grant.Publish) {
			if !tries(forged) || !admits(forged.subject) {
				continue
			}
			tried++
			if forged.prepare != nil {
				forged.prepare(t)
			}
			require.NoError(t, conn.PublishMsg(&natsgo.Msg{Subject: forged.subject, Reply: forged.reply, Data: []byte(forged.body)}))
			require.NoError(t, conn.Flush())
			hub.served(t)
			if forged.settle != nil {
				forged.settle(t)
			}
			hub.settle(t)
			entry := hub.reads(t)
			switch {
			case entry.Kind == bus.LeaderPut && string(entry.Value) == bus.PrivacyAnswerRestricted:
				continue
			case entry.Kind == bus.LeaderPut && string(entry.Value) == bus.PrivacyAnswerOpen:
				found[answerForger{forged.way, forged.copies == "" || admits(forged.copies)}] = true
			default:
				muddied = true
			}
			hub.restrict(t)
		}
		if muddied {
			unknown = append(unknown, name)
		}
		want := map[answerForger]bool{}
		if forger, isNamed := named[name]; isNamed {
			want[forger] = true
			if forger.alone && !hub.readsHiddenMessage(t, conn, grant.Publish) {
				t.Errorf("%s can make a listener read open and does not read each message of Dispatch already", name)
			}
		}
		if !maps.Equal(found, want) {
			t.Errorf("%s makes a listener read open by %v, want %v (%d requests tried)", name, found, want, tried)
		}
		conn.Close()
	}
	t.Logf("the stored answer read as unknown after a request of %q", unknown)
}
