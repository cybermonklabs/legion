package receiver_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

type storeOps struct {
	receiver.Store
	put     func(context.Context, string, []byte) error
	publish func(context.Context, *nats.Msg) (bool, error)
	deleted func(string)
}

func (s storeOps) PutBody(ctx context.Context, name string, body []byte) error {
	if s.put != nil {
		return s.put(ctx, name, body)
	}
	return s.Store.PutBody(ctx, name, body)
}
func (s storeOps) Publish(ctx context.Context, msg *nats.Msg) (bool, error) {
	if s.publish != nil {
		return s.publish(ctx, msg)
	}
	return s.Store.Publish(ctx, msg)
}
func (s storeOps) DeleteBody(ctx context.Context, name string) error {
	if s.deleted != nil {
		s.deleted(name)
	}
	return s.Store.DeleteBody(ctx, name)
}

func realReceiver(t *testing.T, change func(*receiver.Config), options ...intaketest.Option) (*intaketest.Rig, *routeRig) {
	t.Helper()
	rig := intaketest.NewRig(t, options...)
	store, err := receiver.NATSStore(rig.JS)
	require.NoError(t, err)
	served := newRouteRig(t, func(c *receiver.Config) {
		c.Store = store
		if change != nil {
			change(c)
		}
	})
	return rig, served
}

func paddedBody(size int) []byte {
	const prefix = `{"padding":"`
	return []byte(prefix + strings.Repeat("x", size-len(prefix)-2) + `"}`)
}

//nolint:paralleltest // each row reads back a 25 MiB body beside its buffered request.
func TestA2MiBAndA25MiBBodyReadBackWholeBeforeThe2xx(t *testing.T) {
	for _, size := range []int{2 << 20, 25 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			body := paddedBody(size)
			var readBack atomic.Bool
			rig, _ := realReceiver(t, nil, intaketest.BodiesLimit(64<<20))
			store, err := receiver.NATSStore(rig.JS)
			require.NoError(t, err)
			served := newRouteRig(t, func(c *receiver.Config) {
				c.Store = storeOps{Store: store, publish: func(ctx context.Context, msg *nats.Msg) (bool, error) {
					duplicate, err := store.Publish(ctx, msg)
					if err != nil {
						return false, err
					}
					bodies, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
					if err != nil {
						return false, err
					}
					d, err := delivery.Read(ctx, msg, bodies)
					if err != nil {
						return false, err
					}
					if !bytes.Equal(body, d.Body) {
						return false, errors.New("body read back incomplete")
					}
					readBack.Store(true)
					return duplicate, nil
				}}
			})
			answer, readBackFirst := served.serveAfter(intaketest.GitHubRequest(t, "/webhook/github", "push", fmt.Sprint(size), body, nil), &readBack)
			require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
			require.True(t, readBackFirst, "2xx before the entire acknowledged body read back")
			require.Len(t, rig.Objects(t), 1)
			require.Equal(t, uint64(1), rig.Stored(t))
		})
	}
}

func TestADeliveryNotStoredWithinTheBoundGets503(t *testing.T) {
	t.Parallel()
	for _, route := range receiver.Routes() {
		t.Run(string(route.Route), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				served := newRouteRig(t, func(c *receiver.Config) {
					c.Store = &recordingStore{publish: func(context.Context, *nats.Msg) (bool, error) {
						time.Sleep(8 * time.Second)
						return false, nil
					}}
				})
				before := time.Now()
				answer := served.serve(signedRequest(t, route.Route, route.Path, eventBody(t, route.Route)))
				bound := 7 * time.Second
				if route.Route == delivery.Slack {
					bound = 2 * time.Second
				}
				require.Equal(t, http.StatusServiceUnavailable, answer.Code)
				require.Equal(t, bound, time.Since(before))
				time.Sleep(8 * time.Second)
				require.Equal(t, http.StatusServiceUnavailable, answer.Code, "a late acknowledgement changed the answer")
			})
		})
	}
}

func TestABodyNotReadWithin7SecondsGets503(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	server := httptest.NewServer(rig.handler)
	defer server.Close()
	reader, writer := io.Pipe()
	defer writer.Close()
	request := intaketest.GitHubRequest(t, server.URL+"/webhook/github", "push", "slow-body", []byte(`{}`), nil)
	request.Body = reader
	request.ContentLength = 2
	sent := make(chan struct{})
	go func() { _, _ = writer.Write([]byte("{")); close(sent) }()
	before := time.Now()
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	<-sent
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
	require.GreaterOrEqual(t, time.Since(before), 7*time.Second)
	require.Less(t, time.Since(before), 8*time.Second)
	require.Empty(t, rig.store.Calls())
}

func TestASlackEventIsAnsweredWhileGitHubHoldsTheBodyBudget(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 8), make(chan struct{})
	rig := newRouteRig(t, func(c *receiver.Config) {
		c.BodyBudget, c.RoomWait = 4<<20, 10*time.Millisecond
		c.Store = &recordingStore{publish: func(_ context.Context, msg *nats.Msg) (bool, error) {
			if strings.Contains(msg.Subject, ".github.") {
				entered <- struct{}{}
				<-release
			}
			return false, nil
		}}
	})
	answered := make(chan int, 8)
	accepted := 0
	defer func() {
		close(release)
		for range accepted {
			<-answered
		}
	}()
	body := paddedBody(1 << 20)
	// Fill GitHub's share until it refuses more bodies while its earlier
	// publishes hold their charges. A single legacy shared pool would grow
	// past the total here and prevent Slack from reading its first bytes.
	for range 8 {
		go func() { answered <- rig.serve(signedRequest(t, delivery.GitHub, "/webhook/github", body)).Code }()
		select {
		case <-entered:
			accepted++
		case code := <-answered:
			require.Equal(t, http.StatusServiceUnavailable, code)
		}
	}
	require.Positive(t, accepted, "GitHub must actually hold body memory")
	require.Positive(t, intaketest.Count(rig.registry, receiver.RefusalsMetric, map[string]string{"route": "github", "reason": "no_room"}), "the GitHub share was not filled")
	before := time.Now()
	answer := rig.serve(signedRequest(t, delivery.Slack, "/webhook/slack", []byte(slackEvent)))
	require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
	require.Less(t, time.Since(before), 2500*time.Millisecond)
}

func TestSlacksURLVerificationIsAnsweredWithItsChallengeAndStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	answer := rig.serve(intaketest.SlackRequest(t, "/webhook/slack", []byte(`{"type":"url_verification","challenge":"the-challenge"}`), time.Now()))
	require.Equal(t, http.StatusOK, answer.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &body))
	require.Equal(t, "the-challenge", body["challenge"])
	require.Empty(t, rig.store.Calls())
	require.Zero(t, intaketest.Count(rig.registry, receiver.DeliveriesMetric, map[string]string{"outcome": "stored"}), "a challenge is not a stored delivery")
	require.Contains(t, string(rig.registry.Text(receiver.AnswerSecondsMetric)), `envoy_intake_answer_seconds_count{route="slack"} 1`)
	for _, age := range []time.Duration{-301 * time.Second, 301 * time.Second} {
		answer = rig.serve(intaketest.SlackRequest(t, "/webhook/slack", []byte(slackEvent), time.Now().Add(age)))
		require.Equal(t, http.StatusUnauthorized, answer.Code)
	}
}

func TestTheReceiverDeletesItsObjectWhenTheStreamRefuses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		err             error
		duplicate, keep bool
	}{
		{name: "full store", err: receiver.ErrStoreFull}, {name: "duplicate", duplicate: true},
		{name: "late acknowledgement", err: context.DeadlineExceeded, keep: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, served := realReceiver(t, nil)
			store, err := receiver.NATSStore(rig.JS)
			require.NoError(t, err)
			var deleted []string
			served = newRouteRig(t, func(c *receiver.Config) {
				c.Store = storeOps{Store: store, deleted: func(name string) { deleted = append(deleted, name) }, publish: func(ctx context.Context, msg *nats.Msg) (bool, error) {
					if row.keep {
						_, err := store.Publish(ctx, msg)
						if err != nil {
							return false, err
						}
					}
					return row.duplicate, row.err
				}}
			})
			answer := served.serve(signedRequest(t, delivery.GitHub, "/webhook/github", paddedBody(600<<10)))
			if row.duplicate {
				require.Equal(t, http.StatusOK, answer.Code)
			} else {
				require.Equal(t, http.StatusServiceUnavailable, answer.Code)
			}
			if row.keep {
				require.Empty(t, deleted)
				require.Len(t, rig.Objects(t), 1)
				require.Equal(t, uint64(1), rig.Stored(t))
			} else {
				require.Len(t, deleted, 1)
				require.Empty(t, rig.Objects(t))
			}
		})
	}
}

// A reconnect that fails the publish of a delivery the stream has stored, before its
// acknowledgement arrives, leaves the delivery stored: nats.go fails the waiting request with
// nats.ErrDisconnected, which is no answer of the stream's. So the receiver keeps the delivery's
// object and answers store_timeout (R6), as it does after a timeout.
func TestAPublishLostToAReconnectKeepsTheObjectOfTheStoredDelivery(t *testing.T) {
	t.Parallel()
	rig := intaketest.NewRig(t)
	proxy := testnats.StartProxy(t, rig.URL)
	conn := testnats.Connect(t, proxy.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	store, err := receiver.NATSStore(js)
	require.NoError(t, err)
	served := newRouteRig(t, func(c *receiver.Config) { c.Store = store })
	held := proxy.WithholdPublishAck(bus.IntakeDeliveriesStream, 1)
	defer held.Release()
	request := signedRequest(t, delivery.GitHub, "/webhook/github", paddedBody(600<<10))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- served.serve(request) }()
	testwait.Receive(t, "the stream's acknowledgement to be held", held.Held())
	require.NoError(t, conn.ForceReconnect())
	answer := testwait.Receive(t, "the receiver's answer", answered)
	require.Equal(t, http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	require.Contains(t, answer.Body.String(), string(receiver.StoreTimeout))
	require.Equal(t, uint64(1), rig.Stored(t), "the stream did not store the delivery")
	require.Len(t, rig.Objects(t), 1, "the receiver deleted the object of a stored delivery")
}

// A body of unknown length past its route's cap is answered 413 on both routes, Slack's read to its
// cap within Slack's share. provocations[TooLarge] covers a body that declares its length.
//
//nolint:paralleltest // GitHub's row holds a 25 MiB body.
func TestABodyOfUnknownLengthPastItsRouteCapGets413(t *testing.T) {
	for _, route := range receiver.Routes() {
		t.Run(string(route.Route), func(t *testing.T) {
			served := newRouteRig(t, nil)
			limit := 25 << 20
			if route.Route == delivery.Slack {
				limit = 1 << 20
			}
			request := signedRequest(t, route.Route, route.Path, bytes.Repeat([]byte(" "), limit+1))
			request.ContentLength = -1
			answer := served.serve(request)
			require.Equal(t, http.StatusRequestEntityTooLarge, answer.Code, answer.Body.String())
			require.Empty(t, served.store.Calls())
		})
	}
}

// refuseEveryDelivery cuts rig's delivery stream's largest message below a delivery's headers, so
// nats-server answers each publish of a delivery with a JetStream API error.
func refuseEveryDelivery(t *testing.T, rig *intaketest.Rig) {
	t.Helper()
	info, err := rig.JS.StreamInfo(bus.IntakeDeliveriesStream)
	require.NoError(t, err)
	config := info.Config
	config.MaxMsgSize = 64
	_, err = rig.JS.UpdateStream(&config)
	require.NoError(t, err)
}

// A delivery nats-server itself refuses is not stored, so the receiver deletes its attempt's object
// and answers store_error (R6).
func TestARefusalFromTheStreamDeletesTheObjectAndAnswersStoreError(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	refuseEveryDelivery(t, rig)
	answer := served.serve(signedRequest(t, delivery.GitHub, "/webhook/github", paddedBody(600<<10)))
	require.Equal(t, http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	require.Contains(t, answer.Body.String(), string(receiver.StoreError))
	require.Zero(t, rig.Stored(t))
	require.Empty(t, rig.Objects(t), "the receiver kept the object of a delivery the stream refused")
}

// fixedClock is the real clock but for Now, which is at.
type fixedClock struct {
	clock.Clock
	at time.Time
}

func (c fixedClock) Now() time.Time { return c.at }

// wireHeaderBlock is the length of header's block as NATS sends it: the version line, each
// header's name, ": ", value and line end, and the blank line that ends the block.
func wireHeaderBlock(header nats.Header) int {
	n := len("NATS/1.0\r\n") + len("\r\n")
	for name, values := range header {
		for _, value := range values {
			n += headerLine(name, value)
		}
	}
	return n
}

func headerLine(name, value string) int { return len(name) + len(": ") + len(value) + len("\r\n") }

// A signed Slack object whose published header block is exactly the 65,535 bytes nats-server
// stores keeps its event, and one byte more is stored without it; inline and object-backed, each
// stored in the real stream and read back. The clock gives Envoy-Intake-Received its longest form,
// a nanosecond part of nine digits, within the five minutes Slack's signature check allows, and
// the test sizes each block from the headers a stored delivery holds: its message id, the stream it
// expects, its event, received time, digest, size and, where the body is an object, its object's
// name.
func TestASlackObjectAtTheHeaderBlockCapKeepsItsEventAndOneByteMoreIsStoredWithout(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Second).Add(time.Second + 123456789)
	for _, row := range []struct {
		name  string
		pad   int
		block int
	}{
		{name: "inline at the cap", block: 65_535},
		{name: "inline one byte past the cap", block: 65_536},
		{name: "object at the cap", pad: delivery.InlineLimit - 64_000, block: 65_535},
		{name: "object one byte past the cap", pad: delivery.InlineLimit - 64_000, block: 65_536},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sender = "EvLimit"
			body := func(n int) []byte {
				b := fmt.Sprintf(`{"type":%q,"event_id":%q`, strings.Repeat("t", n), sender)
				if row.pad > 0 {
					b += `,"pad":"` + strings.Repeat("p", row.pad) + `"`
				}
				return []byte(b + "}")
			}
			// published is the block of the delivery of a type of n bytes with its event.
			published := func(n int) int {
				b := body(n)
				digest := sha256.Sum256(b)
				block := len("NATS/1.0\r\n") + len("\r\n") +
					headerLine("Nats-Msg-Id", "slack."+bus.SenderToken(sender)) +
					headerLine("Nats-Expected-Stream", bus.IntakeDeliveriesStream) +
					headerLine("Envoy-Intake-Event", strings.Repeat("t", n)) +
					headerLine("Envoy-Intake-Received", at.Format(time.RFC3339Nano)) +
					headerLine("Envoy-Intake-Digest", hex.EncodeToString(digest[:])) +
					headerLine("Envoy-Intake-Size", strconv.Itoa(len(b)))
				if len(b) > delivery.InlineLimit {
					// <route>.<token>.<digest>.<attempt>, the attempt a 22-byte nuid.
					block += headerLine("Envoy-Intake-Object", "slack."+bus.SenderToken(sender)+"."+hex.EncodeToString(digest[:])+"."+strings.Repeat("a", 22))
				}
				return block
			}
			n := 65_000
			for published(n) != row.block {
				n += row.block - published(n)
			}
			require.Equal(t, row.pad > 0, len(body(n)) > delivery.InlineLimit)

			rig, served := realReceiver(t, func(c *receiver.Config) { c.Clock = fixedClock{Clock: clock.Real(), at: at} }, intaketest.BodiesLimit(4<<20))
			answer := served.serve(intaketest.SlackRequest(t, "/webhook/slack", body(n), time.Now()))
			require.Equal(t, http.StatusOK, answer.Code, "a type of %d bytes: %s", n, answer.Body.String())
			msg := intaketest.Take(t, rig.JS, delivery.Slack, 1)[0]
			bodies, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			d, err := delivery.Read(testnats.Context(t), msg, bodies)
			require.NoError(t, err)
			require.Equal(t, body(n), d.Body)
			require.True(t, at.Equal(d.Received), "received %s, the clock read %s", d.Received, at)
			if row.block == 65_535 {
				require.Equal(t, strings.Repeat("t", n), d.Event, "the event was cleared from a block that fits")
				require.Equal(t, 65_535, wireHeaderBlock(msg.Header))
			} else {
				require.Empty(t, d.Event, "the event was kept in a block past the cap")
				require.Equal(t, 65_536-headerLine("Envoy-Intake-Event", strings.Repeat("t", n)), wireHeaderBlock(msg.Header))
			}
		})
	}
}

// A signed Slack delivery whose stored message, its header block as nats.go sends it and its
// content, takes exactly delivery.LargestMessage is stored, and one byte more is refused with 503
// store_error before any object is put, so nothing is left behind; inline, where the content holds
// the event_id and the body, and object-backed, where it holds the event_id alone. The clock gives
// Envoy-Intake-Received its longest form, as in the header block's test.
func TestASlackDeliveryAtTheLargestMessageIsStoredAndOneByteMoreIsRefusedBeforeItsObject(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Second).Add(time.Second + 123456789)
	for _, row := range []struct {
		name    string
		object  bool
		message int
	}{
		{name: "inline at the largest message", message: delivery.LargestMessage},
		{name: "inline one byte past", message: delivery.LargestMessage + 1},
		{name: "object at the largest message", object: true, message: delivery.LargestMessage},
		{name: "object one byte past", object: true, message: delivery.LargestMessage + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := func(id, pad int) []byte {
				return []byte(fmt.Sprintf(`{"type":"e","event_id":%q,"pad":%q}`, strings.Repeat("E", id), strings.Repeat("p", pad)))
			}
			// stored is the size of the stored message of the delivery of b, whose event_id has id
			// bytes: the headers a stored Slack delivery holds, and its content, the length-framed
			// event_id and, for an inline body, the body.
			stored := func(b []byte, id int) int {
				sender := strings.Repeat("E", id)
				digest := sha256.Sum256(b)
				size := len("NATS/1.0\r\n") + len("\r\n") +
					headerLine("Nats-Msg-Id", "slack."+bus.SenderToken(sender)) +
					headerLine("Nats-Expected-Stream", bus.IntakeDeliveriesStream) +
					headerLine("Envoy-Intake-Event", "e") +
					headerLine("Envoy-Intake-Received", at.Format(time.RFC3339Nano)) +
					headerLine("Envoy-Intake-Digest", hex.EncodeToString(digest[:])) +
					headerLine("Envoy-Intake-Size", strconv.Itoa(len(b))) +
					len(strconv.Itoa(id)) + len(":") + id
				if len(b) > delivery.InlineLimit {
					// <route>.<token>.<digest>.<attempt>, the attempt a 22-byte nuid.
					return size + headerLine("Envoy-Intake-Object", "slack."+bus.SenderToken(sender)+"."+hex.EncodeToString(digest[:])+"."+strings.Repeat("a", 22))
				}
				return size + len(b)
			}
			// Each event_id byte adds one to an object-backed message, and two to an inline one,
			// whose body holds the event_id too; the pad, which only the body holds, gives an
			// inline message its odd byte.
			id, perByte := 500_000, 2
			if row.object {
				id, perByte = 1_000_000, 1
			}
			for step := (row.message - stored(body(id, 0), id)) / perByte; step != 0; step = (row.message - stored(body(id, 0), id)) / perByte {
				id += step
			}
			for stored(body(id, 0), id) > row.message {
				id--
			}
			pad := 0
			if !row.object {
				pad = row.message - stored(body(id, 0), id)
			}
			b := body(id, pad)
			require.Equal(t, row.message, stored(b, id), "the test sized no body to its row")
			require.Equal(t, row.object, len(b) > delivery.InlineLimit)

			rig, _ := realReceiver(t, nil, intaketest.BodiesLimit(4<<20))
			store, err := receiver.NATSStore(rig.JS)
			require.NoError(t, err)
			var puts atomic.Int32
			served := newRouteRig(t, func(c *receiver.Config) {
				c.Clock = fixedClock{Clock: clock.Real(), at: at}
				// A 1 MiB object and a 1 MiB message, stored on a loaded test runner.
				c.SlackBound = 7 * time.Second
				c.Store = storeOps{Store: store, put: func(ctx context.Context, name string, body []byte) error {
					puts.Add(1)
					return store.PutBody(ctx, name, body)
				}}
			})
			answer := served.serve(intaketest.SlackRequest(t, "/webhook/slack", b, time.Now()))
			if row.message <= delivery.LargestMessage {
				require.Equal(t, http.StatusOK, answer.Code, "an event_id of %d bytes: %s", id, answer.Body.String())
				msg := intaketest.Take(t, rig.JS, delivery.Slack, 1)[0]
				require.Equal(t, row.message, wireHeaderBlock(msg.Header)+len(msg.Data))
				return
			}
			require.Equal(t, http.StatusServiceUnavailable, answer.Code, "an event_id of %d bytes: %s", id, answer.Body.String())
			require.Contains(t, answer.Body.String(), string(receiver.StoreError))
			require.Zero(t, puts.Load(), "the receiver put the object of a delivery whose message the stream cannot store")
			require.Zero(t, rig.Stored(t))
			require.Empty(t, rig.Objects(t))
		})
	}
}

// A body put is classed as a publish is (receiver.Store): one the store refused stores nothing, so
// the receiver deletes the attempt's object and answers store_error, or full_store for want of
// room; after any other error, a lost connection's or an unreadable acknowledgement's, chunks of it
// may remain, so the object stays for the processor's reclaim and the answer is store_timeout.
func TestABodyPutTheStoreRefusedDeletesItsObjectAndAnyOtherFailureKeepsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		err    error
		reason receiver.Reason
		delete bool
	}{
		{name: "refused before sending", err: errors.Join(receiver.ErrRefused, nats.ErrMaxPayload), reason: receiver.StoreError, delete: true},
		{name: "full store", err: errors.Join(receiver.ErrStoreFull, errors.New("insufficient resources")), reason: receiver.FullStore, delete: true},
		{name: "lost connection", err: nats.ErrDisconnected, reason: receiver.StoreTimeout},
		{name: "unreadable acknowledgement", err: nats.ErrInvalidJSAck, reason: receiver.StoreTimeout},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			served := newRouteRig(t, func(c *receiver.Config) {
				c.Store = storeOps{Store: c.Store, put: func(context.Context, string, []byte) error { return row.err }}
			})
			answer := served.serve(signedRequest(t, delivery.GitHub, "/webhook/github", paddedBody(600<<10)))
			require.Equal(t, http.StatusServiceUnavailable, answer.Code, answer.Body.String())
			require.Contains(t, answer.Body.String(), string(row.reason))
			var deletes, publishes int
			for _, call := range served.store.Calls() {
				switch {
				case strings.HasPrefix(call, "delete "):
					deletes++
				case strings.HasPrefix(call, "publish "):
					publishes++
				}
			}
			require.Zero(t, publishes, "the receiver published a delivery whose body put failed")
			if row.delete {
				require.Equal(t, 1, deletes, "the receiver kept the object of a put the store refused")
			} else {
				require.Zero(t, deletes, "the receiver deleted an object the store may hold")
			}
		})
	}
}

// The NATS store marks as refused (receiver.Store) only an error after which nothing of the write
// can be stored: a refusal nats.go makes before it sends, as of a message above the server's
// max_payload, bodies' refusal of a name that holds no attempt id, and a publish no stream answers.
// A context's end, which nats.go returns both before and after it sends, stays unmarked. The
// stream's own refusal is TestARefusalFromTheStreamDeletesTheObjectAndAnswersStoreError's row, and
// a reconnect's TestAPublishLostToAReconnectKeepsTheObjectOfTheStoredDelivery's.
func TestTheNATSStoreMarksAsRefusedOnlyAWriteNothingOfWhichCanBeStored(t *testing.T) {
	t.Parallel()
	rig := intaketest.NewRig(t)
	store, err := receiver.NATSStore(rig.JS)
	require.NoError(t, err)
	message := func(t *testing.T) *nats.Msg {
		t.Helper()
		msg, err := intaketest.Delivery(delivery.Slack, "EvClass", []byte(`{}`)).Message()
		require.NoError(t, err)
		return msg
	}
	t.Run("above max_payload", func(t *testing.T) {
		msg := message(t)
		msg.Data = make([]byte, rig.Conn.MaxPayload()+1)
		_, err := store.Publish(testnats.Context(t), msg)
		require.ErrorIs(t, err, nats.ErrMaxPayload)
		require.ErrorIs(t, err, receiver.ErrRefused)
	})
	t.Run("no stream answers", func(t *testing.T) {
		msg := message(t)
		msg.Subject = "intake-test.no-stream"
		_, err := store.Publish(testnats.Context(t), msg)
		require.ErrorIs(t, err, nats.ErrNoStreamResponse)
		require.ErrorIs(t, err, receiver.ErrRefused)
	})
	t.Run("a name with no attempt id", func(t *testing.T) {
		err := store.PutBody(testnats.Context(t), "noattempt", []byte("x"))
		require.ErrorIs(t, err, receiver.ErrRefused)
	})
	t.Run("a context's end", func(t *testing.T) {
		ctx, cancel := context.WithCancel(testnats.Context(t))
		cancel()
		_, err := store.Publish(ctx, message(t))
		require.Error(t, err)
		require.NotErrorIs(t, err, receiver.ErrRefused)
		require.NotErrorIs(t, err, receiver.ErrStoreFull)
	})
	require.Zero(t, rig.Stored(t))
}

func TestAnUnsignedRequestAddsNoHookLabel(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	request := badlySigned[delivery.GitHub](t, "/webhook/github", []byte(`{}`), false)
	request.Header.Set("X-GitHub-Hook-ID", "an-attacker-label")
	answer := rig.serve(request)
	require.Equal(t, http.StatusUnauthorized, answer.Code)
	require.NotContains(t, string(rig.registry.Text(receiver.DeliveriesMetric, receiver.RefusalsMetric)), "an-attacker-label")
	require.NotContains(t, rig.logs.String(), "an-attacker-label")
	signed := intaketest.GitHubRequest(t, "/webhook/github", "push", "signed-hook", []byte(`{}`), map[string]string{"X-GitHub-Hook-ID": "a-signed-hook", "X-GitHub-Hook-Installation-Target-Type": "organization"})
	require.Equal(t, http.StatusOK, rig.serve(signed).Code)
	require.Equal(t, int64(1), intaketest.Count(rig.registry, receiver.DeliveriesMetric, map[string]string{"route": "github", "hook": "a-signed-hook", "outcome": "stored"}),
		"a signed request is not counted under its bare X-GitHub-Hook-ID:\n%s", rig.registry.Text(receiver.DeliveriesMetric))
	require.NotContains(t, string(rig.registry.Text(receiver.DeliveriesMetric, receiver.RefusalsMetric)), "organization", "a hook label holds the request's target type")
}

func TestEachStoredGitHubDeliveryIsLoggedWithItsHook(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	for _, kind := range []string{"repository", "organization", "integration"} {
		for range 2 {
			request := intaketest.GitHubRequest(t, "/webhook/github", "push", kind, []byte(`{}`), map[string]string{"X-GitHub-Hook-ID": "hook-" + kind, "X-GitHub-Hook-Installation-Target-Type": kind, "X-GitHub-Hook-Installation-Target-ID": "314159"})
			require.Equal(t, http.StatusOK, served.serve(request).Code)
		}
	}
	lines := intaketest.LinesOf(t, served.logs, "intake stored")
	require.Len(t, lines, 6)
	for i, line := range lines {
		kind := []string{"repository", "organization", "integration"}[i/2]
		require.Equal(t, kind, line["sender_id"])
		require.Equal(t, "hook-"+kind, line["X-GitHub-Hook-ID"])
		require.Equal(t, kind, line["X-GitHub-Hook-Installation-Target-Type"])
		require.Equal(t, "314159", line["X-GitHub-Hook-Installation-Target-ID"])
		require.NotEmpty(t, line["time"])
		want := "stored"
		if i%2 == 1 {
			want = "duplicate"
		}
		require.Equal(t, want, line["outcome"])
	}
	require.Equal(t, uint64(3), rig.Stored(t))
}

func TestEveryIntakeMetricHasTheNameAndLabelsTheSpecGives(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	rig.serve(signedRequest(t, delivery.GitHub, "/webhook/github", []byte(`{}`)))
	rig.serve(badlySigned[delivery.Slack](t, "/webhook/slack", []byte(slackEvent), true))
	text := string(rig.registry.Text(receiver.DeliveriesMetric, receiver.RefusalsMetric, receiver.AnswerSecondsMetric))
	require.Contains(t, text, `envoy_intake_deliveries_total{route="github",hook="`+intaketest.FirstAppHookID+`",outcome="stored"} 1`)
	require.Contains(t, text, `envoy_intake_refusals_total{route="slack",hook="unverified",reason="bad_signature"} 1`)
	require.Contains(t, text, `envoy_intake_answer_seconds_count{route="github"} 1`)
	require.Contains(t, text, `envoy_intake_answer_seconds_count{route="slack"} 1`)
}

func TestTheReceiverAnswers503AtEachLiveStoreLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		option intaketest.Option
		body   []byte
	}{
		{"bytes", intaketest.DeliveriesLimit(2 << 10), paddedBody(400)},
		{"messages", intaketest.DeliveriesMessages(2), []byte(`{}`)},
		{"objects", intaketest.BodiesLimit(2 << 20), paddedBody(600 << 10)},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, served := realReceiver(t, nil, row.option)
			var accepted [][]byte
			for n := 0; ; n++ {
				require.Less(t, n, 30, "store never filled")
				request := intaketest.GitHubRequest(t, "/webhook/github", "push", fmt.Sprint(n), row.body, nil)
				answer := served.serve(request)
				if answer.Code == http.StatusServiceUnavailable {
					break
				}
				require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
				accepted = append(accepted, row.body)
			}
			require.NotEmpty(t, accepted)
			require.Equal(t, uint64(len(accepted)), rig.Stored(t))
			bodies, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			for i, msg := range intaketest.Take(t, rig.JS, delivery.GitHub, len(accepted)) {
				d, err := delivery.Read(testnats.Context(t), msg, bodies)
				require.NoError(t, err)
				require.Equal(t, accepted[i], d.Body)
			}
			require.Contains(t, served.logs.String(), `"reason":"full_store"`)
		})
	}
}

func TestTheReceiverStoresDuplicateAndArbitraryIDs(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	ids := []string{"same", "same ", "a.b", "a b", "*", ">", strings.Repeat("x", 300), strings.Repeat("L", 70<<10), "a\nline\rbreak"}
	for _, id := range ids {
		for range 2 {
			body, err := json.Marshal(map[string]any{"type": "event_callback", "event_id": id, "event": map[string]string{"type": "app_mention"}})
			require.NoError(t, err)
			answer := served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now()))
			require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
		}
	}
	require.Equal(t, http.StatusOK, served.serve(intaketest.GitHubRequest(t, "/webhook/github", "push", "same", []byte(`{}`), nil)).Code)
	require.Equal(t, uint64(len(ids)+1), rig.Stored(t))
	for i, msg := range intaketest.Take(t, rig.JS, delivery.Slack, len(ids)) {
		identity := intaketest.Identity(t, delivery.Slack, ids[i], msg.Header.Get("Envoy-Intake-Digest"))
		require.Equal(t, delivery.MessageID(identity), msg.Header.Get(nats.MsgIdHdr))
		require.True(t, strings.HasPrefix(msg.Subject, delivery.Filter(delivery.Slack)[:len(delivery.Filter(delivery.Slack))-1]+identity.Token()+"."))
		d, err := delivery.Read(testnats.Context(t), msg, nil)
		require.NoError(t, err)
		require.Equal(t, ids[i], d.SenderID)
		for _, values := range msg.Header {
			for _, value := range values {
				require.NotEqual(t, ids[i], value)
			}
		}
	}
}

// The receiver stores both deliveries, each under its own route.
func TestEqualIdsOnTheTwoRoutesAreBothStored(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	require.Equal(t, http.StatusOK, served.serve(intaketest.GitHubRequest(t, "/webhook/github", "issue_comment", "equal", intaketest.GitHubFixture(t, "issue-comment-created.json"), nil)).Code)
	body := []byte(strings.Replace(slackEvent, "Ev0PV52K21", "equal", 1))
	require.Equal(t, http.StatusOK, served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())).Code)
	require.Equal(t, uint64(2), rig.Stored(t))
	for _, route := range delivery.Routes() {
		d, err := delivery.Read(testnats.Context(t), intaketest.Take(t, rig.JS, route, 1)[0], nil)
		require.NoError(t, err)
		require.Equal(t, "equal", d.SenderID, "the delivery stored on %s", route)
	}
}

// A refusal line written before the signature checks carries at most the first 128 bytes of the
// unverified X-GitHub-Delivery in its sender_id: the signature covers no header, and the public
// server reads up to 48 KiB of them.
func TestAnUnverifiedDeliveryIDIsCutTo128BytesInItsRefusalLine(t *testing.T) {
	t.Parallel()
	rig := newRouteRig(t, nil)
	id := strings.Repeat("0123456789", 20)
	request := intaketest.GitHubRequest(t, "/webhook/github", "push", id, []byte(`{}`), nil)
	request.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("0", 64))
	answer := rig.serve(request)
	require.Equal(t, http.StatusUnauthorized, answer.Code, answer.Body.String())
	lines := intaketest.LinesOf(t, rig.logs, receiver.RefusedLine)
	require.Len(t, lines, 1, "one %q line for the 401:\n%s", receiver.RefusedLine, rig.logs.String())
	require.Equal(t, id[:128], lines[0]["sender_id"])
}
