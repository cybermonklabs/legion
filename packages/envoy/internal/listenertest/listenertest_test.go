//go:build unix

package listenertest_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testnats.Main(m) }))
}

// A stand-in answers each frame published on its session's relay subject by its rule, on the
// frame's own reply subject, and counts the frames it received and the replies it sent by word: a
// rule of received and done, nak, nothing, and a function of the frame. A connection probe is
// answered done and counted apart, never as a frame or a receipt, and a silenced stand-in answers
// neither while it still counts what it takes. A reply the test sends later (Reply) is counted too.
func TestTheStandInAnswersEachFrameByItsRule(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	listener := testnats.Connect(t, url)
	for _, row := range []struct {
		name string
		rule listenertest.Rule
		// want is the replies each of the two frames is answered with.
		want [2][]string
	}{
		{"received and done", listenertest.Done, [2][]string{{bus.RelayReplyReceived, bus.RelayReplyDone}, {bus.RelayReplyReceived, bus.RelayReplyDone}}},
		{"nak", listenertest.Nak, [2][]string{{bus.RelayReplyNak}, {bus.RelayReplyNak}}},
		{"nothing", listenertest.Nothing, [2][]string{nil, nil}},
		{"a function of the frame", func(frame listenertest.Frame) []string {
			if frame.Number == 1 {
				return []string{bus.RelayReplyReceived, bus.RelayReplyProgress}
			}
			return []string{bus.RelayReplyDone}
		}, [2][]string{{bus.RelayReplyReceived, bus.RelayReplyProgress}, {bus.RelayReplyDone}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_standin_" + strings.ReplaceAll(row.name, " ", "_")
			standIn := listenertest.StartStandIn(t, testnats.Connect(t, url), session, row.rule)
			answers := func(frame int) []string {
				t.Helper()
				inbox := nats.NewInbox()
				replies, err := listener.SubscribeSync(inbox)
				if err != nil {
					t.Fatalf("subscribe to the replies of frame %d: %v", frame, err)
				}
				defer func() { _ = replies.Unsubscribe() }()
				if err := listener.PublishMsg(&nats.Msg{Subject: bus.DeliverSubject(session), Reply: inbox, Data: []byte("frame " + strconv.Itoa(frame))}); err != nil {
					t.Fatalf("publish frame %d: %v", frame, err)
				}
				if got := standIn.Next(t); got.Number != frame || string(got.Msg.Data) != "frame "+strconv.Itoa(frame) || got.Msg.Reply != inbox {
					t.Fatalf("the stand-in took frame %d %q on %s, want frame %d on %s", got.Number, got.Msg.Data, got.Msg.Reply, frame, inbox)
				}
				var words []string
				for range row.want[frame-1] {
					msg, err := replies.NextMsgWithContext(testwait.Context(t))
					if err != nil {
						t.Fatalf("the reply to frame %d: %v", frame, err)
					}
					words = append(words, string(msg.Data))
				}
				return words
			}
			for frame := 1; frame <= 2; frame++ {
				if got := answers(frame); !slices.Equal(got, row.want[frame-1]) {
					t.Fatalf("frame %d was answered %v, want %v", frame, got, row.want[frame-1])
				}
			}
			counts := map[string]int{}
			receipts := 0
			for _, replies := range row.want {
				for _, word := range replies {
					counts[word]++
					if word == bus.RelayReplyReceived || word == bus.RelayReplyDone {
						receipts++
					}
				}
			}
			for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak} {
				if got := standIn.Sent(word); got != counts[word] {
					t.Errorf("the stand-in counts %d replies of %s, want %d", got, word, counts[word])
				}
			}
			if standIn.Frames() != 2 || standIn.Receipts() != receipts || standIn.Probes() != 0 {
				t.Errorf("the stand-in counts %d frames, %d receipts and %d probes, want 2, %d and 0", standIn.Frames(), standIn.Receipts(), standIn.Probes(), receipts)
			}
		})
	}

	t.Run("a probe, silence and a later reply", func(t *testing.T) {
		const session = "ses_standin_probe"
		standIn := listenertest.StartStandIn(t, testnats.Connect(t, url), session, listenertest.Done)
		ctx := testwait.Context(t)
		probe := &nats.Msg{Subject: bus.DeliverSubject(session), Header: nats.Header{bus.ConnectionProbeHeader: []string{"1"}}}
		answer, err := listener.RequestMsgWithContext(ctx, probe)
		if err != nil || string(answer.Data) != bus.RelayReplyDone {
			t.Fatalf("the stand-in answered the probe %v, %v; want %s", answer, err, bus.RelayReplyDone)
		}
		standIn.Silence(true)
		inbox := nats.NewInbox()
		replies, err := listener.SubscribeSync(inbox)
		if err != nil {
			t.Fatalf("subscribe to the replies: %v", err)
		}
		if err := listener.PublishMsg(&nats.Msg{Subject: bus.DeliverSubject(session), Reply: inbox, Data: []byte("silenced")}); err != nil {
			t.Fatalf("publish a frame: %v", err)
		}
		frame := standIn.Next(t)
		standIn.Reply(frame, bus.RelayReplyNak)
		if msg, err := replies.NextMsgWithContext(ctx); err != nil || string(msg.Data) != bus.RelayReplyNak {
			t.Fatalf("the first reply to the silenced frame is %v, %v; want the test's own %s", msg, err, bus.RelayReplyNak)
		}
		if standIn.Frames() != 1 || standIn.Probes() != 1 || standIn.Receipts() != 0 || standIn.Sent(bus.RelayReplyDone) != 1 || standIn.Sent(bus.RelayReplyNak) != 1 {
			t.Errorf("the stand-in counts %d frames, %d probes, %d receipts, %d dones and %d naks; want 1, 1, 0, 1 (the probe's) and 1",
				standIn.Frames(), standIn.Probes(), standIn.Receipts(), standIn.Sent(bus.RelayReplyDone), standIn.Sent(bus.RelayReplyNak))
		}
	})
}

// A listener Start starts serves on the loopback port the test held for it, says that address in
// its listening line and answers /livez at URL; it stops at SIGTERM. Started from the observation
// build with listener-before-bind held, it serves its control server, its start waits at the bind
// with the hold listed as reached and the listener not ready, and it becomes ready once the test
// releases the hold.
func TestAListenerStartsOnThePortTheTestHolds(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	listening := func(t *testing.T, listener *listenertest.Listener) {
		t.Helper()
		listener.WaitForOutput(t, `"msg":"envoy-listener listening"`)
		var addr string
		for line := range strings.Lines(listener.Output.Lines(`"msg":"envoy-listener listening"`)) {
			var record struct {
				Addr string `json:"addr"`
			}
			if json.Unmarshal([]byte(line), &record) == nil {
				addr = record.Addr
			}
		}
		if want := "127.0.0.1:" + strconv.Itoa(listener.Port); addr != want || listener.URL != "http://"+want {
			t.Fatalf("the listener says it listens on %q and is reached at %s, want %s, the port the test held", addr, listener.URL, want)
		}
		client := &http.Client{Transport: &http.Transport{}}
		defer client.CloseIdleConnections()
		testwait.Until(t, "the listener to answer /livez at "+listener.URL, func() (string, bool) {
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, listener.URL+"/livez", nil)
			if err != nil {
				t.Fatalf("build the /livez request: %v", err)
			}
			response, err := client.Do(request)
			if err != nil {
				return err.Error(), false
			}
			_ = response.Body.Close()
			return response.Status, response.StatusCode < http.StatusInternalServerError
		})
	}

	t.Run("the ordinary build", func(t *testing.T) {
		t.Parallel()
		listener := listenertest.Start(t, listenertest.Options{NATSURL: url, MachineID: "listenertest-held-port", Token: "listenertest-token"})
		listening(t, listener)
		if listener.Control != nil {
			t.Fatal("a listener started without Observe has a control client")
		}
		listener.Signal(t, syscall.SIGTERM)
		listener.WaitExit(t, "SIGTERM")
		if _, exited := listener.ExitCode(); !exited {
			t.Fatal("the listener's exit was waited for and it reads as running")
		}
	})

	t.Run("the observation build, held at its bind", func(t *testing.T) {
		t.Parallel()
		listener := listenertest.Start(t, listenertest.Options{
			Binary:  listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}}),
			NATSURL: url, MachineID: "listenertest-observed", Token: "listenertest-token",
			Observe: true, Holds: []string{listenertest.BarrierListenerBeforeBind},
		})
		listening(t, listener)
		holds := listener.Control.Holds(t)
		if len(holds) != 1 || holds[0].Barrier != listenertest.BarrierListenerBeforeBind || holds[0].Selector != (listenertest.Selector{}) {
			t.Fatalf("the listener holds %+v, want the one process-wide hold of %s its start was given", holds, listenertest.BarrierListenerBeforeBind)
		}
		reached := listener.Control.AwaitReached(t, 0, holds[0])
		const ready = `"msg":"envoy-listener ready (NATS connected)"`
		if lines := listener.Output.Lines(ready); len(lines) != 0 {
			t.Fatalf("the listener says it is ready while its bind is held: %v", lines)
		}
		if holds := listener.Control.Holds(t); len(holds) != 1 || len(holds[0].Reached) != 1 {
			t.Fatalf("the listener holds %+v, want its bind hold with the one reach it holds", holds)
		}
		listener.Control.Release(t, holds[0].ID)
		listener.WaitForOutput(t, ready)
		released := listener.Control.Await(t, reached.Seq, "the bind hold's release", func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventReleased && event.Hold == holds[0].ID
		})
		if released.Barrier != listenertest.BarrierListenerBeforeBind {
			t.Fatalf("the release names barrier %q, want %s", released.Barrier, listenertest.BarrierListenerBeforeBind)
		}
		if holds := listener.Control.Holds(t); len(holds) != 0 {
			t.Fatalf("the listener holds %+v after the release, want none", holds)
		}
	})
}

// A listener Start starts with PublicURL takes a broker access token whose DPoP proof a real
// client signed for the URL Start hands back: the listener asks the trade broker's introspection
// route about the token and answers the session's read of a role, here the 404 of a role nobody
// claimed. The control is a listener whose public URL names another origin, which refuses the
// same request 401, so the admission is the origin's. Both take broker tokens from the trade
// broker with an account token of their own.
func TestAListenerStartedWithItsPublicURLTakesATokenProvedForThatURL(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	brokerEnv := []string{
		"ENVOY_AGENT_SECRETS_URL=" + broker.Server.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + write("account-token", "the listener's own account token"),
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const session = "ses_public_url"
	brokerHTTP := cipherclient.HTTPClient()
	brokerTransport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(brokerTransport.CloseIdleConnections)
	brokerHTTP.Transport = brokerTransport
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.Server.URL), Key: key, Subject: cipherclient.NewProjectedToken(write("pod-token", "pod-token")),
		Session: session, NoLauncherCredential: true, HTTP: brokerHTTP,
	})
	if err != nil {
		t.Fatal(err)
	}
	listenerTransport := &http.Transport{}
	t.Cleanup(listenerTransport.CloseIdleConnections)
	presenting := &http.Client{Transport: cipherclient.NewTokenTransport(client, listenerTransport)}
	readRole := func(t *testing.T, listener *listenertest.Listener) int {
		t.Helper()
		listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, listener.URL+"/v1/roles/public-url-role", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := presenting.Do(request)
		if err != nil {
			t.Fatalf("read the role through %s: %v", listener.URL, err)
		}
		_ = response.Body.Close()
		return response.StatusCode
	}

	own := listenertest.Start(t, listenertest.Options{NATSURL: url, MachineID: "listenertest-public-url", Token: "listenertest-token", PublicURL: true, Env: brokerEnv})
	if status := readRole(t, own); status != http.StatusNotFound {
		t.Fatalf("the read of an unclaimed role on a token proved for %s answered %d, want 404:\n%s", own.URL, status, own.Output.String())
	}
	if !slices.ContainsFunc(broker.Presented(), func(answer ciphertoken.Introspection) bool { return answer.Active && answer.Session == session }) {
		t.Fatalf("the listener asked the trade broker about no live token of %s: %+v", session, broker.Presented())
	}

	other := listenertest.Start(t, listenertest.Options{NATSURL: url, MachineID: "listenertest-public-url-other", Token: "listenertest-token",
		Env: append(slices.Clone(brokerEnv), "ENVOY_PUBLIC_URL=http://127.0.0.1:1")})
	if status := readRole(t, other); status != http.StatusUnauthorized {
		t.Fatalf("the read on a token proved for %s by a listener whose public URL names another origin answered %d, want 401", other.URL, status)
	}
}

// A probe received while silenced is not a sent done reply. A following frame on the same
// subscription is the processing barrier, so the receipt count cannot hide an unanswered probe.
func TestASilencedProbeCannotSubtractAFrameReceipt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	publisher := testnats.Connect(t, url)
	const session = "ses_standin_silent_probe"
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, url), session, listenertest.Done)
	probe := &nats.Msg{Subject: bus.DeliverSubject(session), Header: nats.Header{bus.ConnectionProbeHeader: []string{"1"}}}
	answer, err := publisher.RequestMsgWithContext(testwait.Context(t), probe)
	if err != nil || string(answer.Data) != bus.RelayReplyDone {
		t.Fatalf("the answered probe = %v, %v; want done", answer, err)
	}
	testwait.Eventually(t, "the successful probe done to be counted", func() bool { return standIn.Sent(bus.RelayReplyDone) == 1 })
	standIn.Silence(true)
	probe.Reply = nats.NewInbox()
	if err := publisher.PublishMsg(probe); err != nil {
		t.Fatal(err)
	}
	if err := publisher.PublishMsg(&nats.Msg{Subject: bus.DeliverSubject(session), Reply: nats.NewInbox(), Data: []byte("after the silent probe")}); err != nil {
		t.Fatal(err)
	}
	frame := standIn.Next(t)
	if standIn.Probes() != 2 || standIn.Receipts() != 0 || standIn.Sent(bus.RelayReplyDone) != 1 {
		t.Fatalf("after the silent probe: %d probes, %d receipts, %d dones; want 2, 0 and the first probe's 1 done",
			standIn.Probes(), standIn.Receipts(), standIn.Sent(bus.RelayReplyDone))
	}
	standIn.Reply(frame, bus.RelayReplyReceived)
	standIn.Reply(frame, bus.RelayReplyDone)
	if standIn.Receipts() != 2 || standIn.Sent(bus.RelayReplyDone) != 2 {
		t.Fatalf("after answering the frame: %d receipts and %d dones; want 2 receipts and the probe's plus the frame's done", standIn.Receipts(), standIn.Sent(bus.RelayReplyDone))
	}
}

func TestEachOpenerMakesItsBucketAsTheListenerDoes(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	const ciTTL = 7 * 24 * time.Hour // cmd/listener passes this age to cistore.Open.
	const sessionMaxAge = 72 * time.Hour
	listenertest.OpenCIStore(t, conn, cistore.WithTTL(ciTTL))
	listenertest.OpenRoleRegistry(t, conn)
	listenertest.OpenSessionRegistry(t, conn, session.WithSessionMaxAge(sessionMaxAge))

	for _, row := range []struct {
		bucket string
		maxAge time.Duration
	}{
		{bus.CIStateBucket, ciTTL},
		{bus.InterestBucket, 0},
		{bus.RoleClaimBucket, 0},
		{bus.SessionBucket, sessionMaxAge},
	} {
		t.Run(row.bucket, func(t *testing.T) {
			info, err := js.StreamInfo("KV_"+row.bucket, testnats.MaxWait(t))
			require.NoError(t, err)
			require.Equal(t, []string{"$KV." + row.bucket + ".>"}, info.Config.Subjects)
			require.Equal(t, row.maxAge, info.Config.MaxAge)
			require.Equal(t, nats.FileStorage, info.Config.Storage)
			require.Equal(t, 1, info.Config.Replicas)
		})
	}
}
