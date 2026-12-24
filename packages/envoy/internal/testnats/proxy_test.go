//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	// The proxy reads a connection's operations in order, so once it has recorded this last
	// request it has read the publish before it.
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
