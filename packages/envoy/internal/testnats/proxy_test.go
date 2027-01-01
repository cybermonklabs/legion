//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The proxy records each JetStream API request a client sends through it, as the client sent it:
// one the server's grant refuses among them, since the proxy reads it before the server judges
// it, and for each stored-message get the seq, next_by_subj and last_by_subj its body names. A
// publish on any other subject is no API request.
func TestTheProxyRecordsEachAPIRequestAClientSendsARefusedOneAndEachGetsFields(t *testing.T) {
	t.Parallel()
	const refused, get = "$JS.API.STREAM.INFO.REFUSED", "$JS.API.STREAM.MSG.GET.GETS"
	seed, user := User(t)
	uri := StartNkeyDenied(t, user, refused)
	admin := Connect(t, uri)
	defer admin.Close()
	CreateStreamOn(t, admin, natsgo.StreamConfig{Name: "GETS", Subjects: []string{"gets.>"}})
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, subject := range []string{"gets.a", "gets.b"} {
		if _, err := js.Publish(subject, []byte(subject)); err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
	}
	proxy := StartProxy(t, uri)
	client, err := ConnectSeed(t, proxy.URL(), seed)
	if err != nil {
		t.Fatalf("connect through the proxy as the denied user: %v", err)
	}
	defer client.Close()

	if err := client.Publish(refused, nil); err != nil {
		t.Fatalf("publish %s: %v", refused, err)
	}
	testwait.Until(t, "the server's refusal of "+refused, func() (error, bool) {
		last := client.LastError()
		return last, errors.Is(last, natsgo.ErrPermissionViolation) && strings.Contains(last.Error(), refused)
	})
	bodies := []string{`{"seq":1}`, `{"seq":1,"next_by_subj":"gets.b"}`, `{"last_by_subj":"gets.a"}`}
	for _, body := range bodies {
		if _, err := client.Request(get, []byte(body), left(t)); err != nil {
			t.Fatalf("get %s: %v", body, err)
		}
	}
	if err := client.Publish("gets.c", nil); err != nil {
		t.Fatalf("publish gets.c: %v", err)
	}
	const last = "$JS.API.STREAM.INFO.GETS"
	if _, err := client.Request(last, nil, left(t)); err != nil {
		t.Fatalf("request %s: %v", last, err)
	}
	recorded := testwait.Until(t, "the proxy's record of "+last, func() ([]APIRequest, bool) {
		requests := proxy.Traffic().APIRequests
		return requests, slices.ContainsFunc(requests, func(r APIRequest) bool { return r.Subject == last })
	})

	var asked []APIRequest
	for _, request := range recorded {
		if !strings.HasPrefix(request.Subject, "$JS.API.") {
			t.Errorf("the proxy recorded %s, which is no JetStream API request", request.Subject)
		}
		if request.Subject == refused || request.Subject == get {
			asked = append(asked, request)
		}
	}
	want := []APIRequest{
		{Subject: refused},
		{Subject: get, Get: &StoredMessageGet{Seq: 1}},
		{Subject: get, Get: &StoredMessageGet{Seq: 1, NextBySubject: "gets.b"}},
		{Subject: get, Get: &StoredMessageGet{LastBySubject: "gets.a"}},
	}
	if !slices.EqualFunc(asked, want, func(a, b APIRequest) bool {
		return a.Subject == b.Subject && (a.Get == nil) == (b.Get == nil) && (a.Get == nil || *a.Get == *b.Get)
	}) {
		t.Fatalf("the proxy recorded %s, want %s", describeRequests(asked), describeRequests(want))
	}
}

func TestTheProxyRecordsAPIRequestsBeforeTheirCompletionCrosses(t *testing.T) {
	t.Parallel()
	const subject, reply = "$JS.API.CONSUMER.INFO.TEST.reader", "_INBOX.proxy-time"
	for _, operation := range []string{
		"PUB " + subject + " " + reply + " 0\r\n\r\n",
		"PUB " + subject + " " + reply + " 2\r\n{}\r\n",
		"HPUB " + subject + " " + reply + " 12 14\r\nNATS/1.0\r\n\r\n{}\r\n",
	} {
		for split := 1; split < len(operation); split++ {
			t.Run(fmt.Sprintf("%s/split-%d", strings.Fields(operation)[0], split), func(t *testing.T) {
				at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
				proxy := &Proxy{clock: clocktest.New(at), changed: make(chan struct{})}
				var forwarded []byte
				recorded := 0
				parser := &clientOperations{requested: func(request APIRequest) {
					if len(forwarded) >= len(operation) {
						t.Fatal("the request completed at the server before its capture")
					}
					proxy.recordAPIRequest(request)
					recorded++
				}}
				for _, piece := range []string{operation[:split], operation[split:]} {
					forwarded = append(forwarded, parser.split([]byte(piece), nil, nil, time.Time{})...)
				}
				requests := proxy.Traffic().APIRequests
				if recorded != 1 || len(requests) != 1 {
					t.Fatalf("recorded %d requests, traffic %+v, want one", recorded, requests)
				}
				if got := requests[0]; got.Subject != subject || got.Reply != reply || !got.At.Equal(at) {
					t.Fatalf("captured %+v, want subject %s, reply %s and pre-forward time %s", got, subject, reply, at)
				}
				if string(forwarded) != operation {
					t.Fatalf("forwarded %q, want %q", forwarded, operation)
				}
			})
		}
	}
}

func describeRequests(requests []APIRequest) string {
	described := make([]string, len(requests))
	for i, request := range requests {
		described[i] = request.Subject
		if request.Get != nil {
			described[i] += fmt.Sprintf(" %+v", *request.Get)
		}
	}
	return "[" + strings.Join(described, ", ") + "]"
}

func throughAProxy(t *testing.T) (client *natsgo.Conn, proxy *Proxy, arrived <-chan string) {
	t.Helper()
	_, url := Start(t)
	reader := Connect(t, url)
	messages := make(chan string, 1<<16)
	if _, err := reader.Subscribe("sends.>", func(m *natsgo.Msg) { messages <- string(m.Data) }); err != nil {
		t.Fatal(err)
	}
	if err := reader.Flush(); err != nil {
		t.Fatal(err)
	}
	proxy = StartProxy(t, url)
	return Connect(t, proxy.URL()), proxy, messages
}

func TestAReleaseKeepsTheOrderOfTheSendsBehindIt(t *testing.T) {
	t.Parallel()
	client, proxy, arrived := throughAProxy(t)
	send := func(body string) {
		t.Helper()
		if err := client.Publish("sends.a", []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	held := proxy.Withhold("sends.a", "")
	send("first")
	testwait.Receive(t, "the first send to be held", held.Held())

	held.mu.Lock()
	unlock := sync.OnceFunc(held.mu.Unlock)
	defer unlock()
	ids := make(chan uint64, 1)
	go func() {
		ids <- goroutinetest.ID()
		held.Release()
	}()
	release := testwait.Receive(t, "the release's goroutine", ids)
	testwait.Until(t, "the release to wait for what the hold keeps", func() (string, bool) {
		trace, _ := goroutinetest.Trace(release)
		return trace, strings.Contains(trace, "[sync.Mutex.Lock") && strings.Contains(trace, "Release") && !strings.Contains(trace, "stopWithholding")
	})
	send("second")
	waiting := fmt.Sprintf("(*Withheld).hold(%p", held)
	testwait.Until(t, "the second send to pass the hold or to wait at it", func() (int, bool) {
		passed := len(arrived)
		return passed, passed > 0 || slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool { return strings.Contains(trace, waiting) })
	})
	unlock()
	for _, want := range []string{"first", "second"} {
		if got := testwait.Receive(t, "a send at the server", arrived); got != want {
			t.Fatalf("the %s send arrived in the place of the %s", got, want)
		}
	}
}

func TestAWithholdFromAMessageHoldsEveryLaterOne(t *testing.T) {
	t.Parallel()
	client, proxy, arrived := throughAProxy(t)
	held := proxy.WithholdFrom("sends.b", "start")
	defer held.Drop()
	sends := [][2]string{{"sends.a", "start of another"}, {"sends.b", "before"}, {"sends.b", "start"}, {"sends.a", "second"}, {"sends.c", "third"}, {"sends.b", ""}}
	for _, send := range sends {
		if err := client.Publish(send[0], []byte(send[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.Flush(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the first match and the sends after it to be held", func() (int, bool) {
		count := held.Count()
		return count, count == 4
	})
	for _, send := range sends[:2] {
		if got := testwait.Receive(t, "a send before the first match", arrived); got != send[1] {
			t.Fatalf("%q arrived, want %q", got, send[1])
		}
	}
	if len(arrived) != 0 {
		t.Fatalf("%d sends arrived past the first match before the release", len(arrived))
	}
	held.Release()
	for _, send := range sends[2:] {
		if got := testwait.Receive(t, "a send held", arrived); got != send[1] {
			t.Fatalf("%q arrived after the release, want %q", got, send[1])
		}
	}
}
