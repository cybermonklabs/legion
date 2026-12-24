//go:build unix

package testnats

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// ProxyRecordSubjects keeps the subject of every PUB and HPUB the clients send through the proxy,
// in the order the proxy reads them: a PUB and an HPUB, each with and without a reply subject, a
// payload that holds the text of a PUB line, which is no publish, and a payload that takes more
// than three of the proxy's reads, after which the next publish is still read whole; then a second
// client's publish, sent once the first client's flush is answered. TakeSubjects returns them and
// forgets them, so a second call returns only what was published after the first, and a third,
// with nothing published since, returns none. A proxy started without the option fails the test
// that asks it for subjects, rather than answering none as if no client had published.
func TestTheProxyRecordsEveryPublishedSubjectInOrder(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri, ProxyRecordSubjects())
	first := connectThroughProxy(t, proxy)
	second := connectThroughProxy(t, proxy)
	header := natsgo.Header{"Envoy-Test": []string{"recorded"}}
	publishAll(t, first,
		&natsgo.Msg{Subject: "proxy.subjects.plain", Data: []byte("one")},
		&natsgo.Msg{Subject: "proxy.subjects.headers", Header: header, Data: []byte("two")},
		&natsgo.Msg{Subject: "proxy.subjects.reply", Reply: "proxy.subjects.inbox", Data: []byte("three")},
		&natsgo.Msg{Subject: "proxy.subjects.headers-reply", Reply: "proxy.subjects.inbox", Header: header, Data: []byte("four")},
		&natsgo.Msg{Subject: "proxy.subjects.mimic", Data: []byte("PUB proxy.subjects.inside 3\r\nnot\r\n")},
		&natsgo.Msg{Subject: "proxy.subjects.large", Data: bytes.Repeat([]byte("x"), 3*proxyReadBuffer+1)},
		&natsgo.Msg{Subject: "proxy.subjects.after-large", Header: header, Data: []byte("five")},
	)
	publishAll(t, second, &natsgo.Msg{Subject: "proxy.subjects.second", Data: []byte("six")})
	want := []string{
		"proxy.subjects.plain",
		"proxy.subjects.headers",
		"proxy.subjects.reply",
		"proxy.subjects.headers-reply",
		"proxy.subjects.mimic",
		"proxy.subjects.large",
		"proxy.subjects.after-large",
		"proxy.subjects.second",
	}
	if got := proxy.TakeSubjects(t); !slices.Equal(got, want) {
		t.Fatalf("the proxy recorded %q, want every published subject in order: %q", got, want)
	}

	publishAll(t, first, &natsgo.Msg{Subject: "proxy.subjects.later", Header: header, Data: []byte("seven")})
	if got := proxy.TakeSubjects(t); !slices.Equal(got, []string{"proxy.subjects.later"}) {
		t.Fatalf("after a TakeSubjects the proxy recorded %q, want only the later publish", got)
	}
	if got := proxy.TakeSubjects(t); len(got) != 0 {
		t.Fatalf("with nothing published since the last TakeSubjects the proxy recorded %q, want none", got)
	}

	unrecorded := StartProxy(t, uri)
	failed := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		unrecorded.TakeSubjects(failed)
	}()
	receive(t, boundOf(t), "TakeSubjects on a proxy that records no subjects to fail its test", done)
	if !strings.Contains(failed.message, "ProxyRecordSubjects") {
		t.Fatalf("TakeSubjects on a proxy started without ProxyRecordSubjects failed with %q, want a failure naming the option", failed.message)
	}
}

// RecordPublishes keeps the subject and the header block of each PUB and HPUB the clients send
// through the proxy on a subject that begins with its prefix, from the call on, in the order the
// proxy reads them: an HPUB with and without a reply subject, a PUB, whose message has no header
// block, a header block that takes more than one of the proxy's reads, and a second client's HPUB.
// The block of two lines holds two values of one key, since nats.go writes a header's keys in the
// order its map gives them and the values of a key in their order.
// It keeps no publish sent before the call, none on a subject outside the prefix, and none that a
// payload holds the text of.
func TestTheProxyRecordsTheHeadersOfEachPublishUnderAPrefix(t *testing.T) {
	t.Parallel()
	proxy := StartProxy(t, URL(t))
	first := connectThroughProxy(t, proxy)
	second := connectThroughProxy(t, proxy)
	publishAll(t, first, &natsgo.Msg{Subject: "proxy.headers.kept.before", Header: natsgo.Header{"Envoy-Test": {"before"}}, Data: []byte("zero")})
	recorded := proxy.RecordPublishes("proxy.headers.kept.")
	large := strings.Repeat("y", proxyReadBuffer+1)
	publishAll(t, first,
		&natsgo.Msg{Subject: "proxy.headers.kept.one", Header: natsgo.Header{"Envoy-Test": {"one"}}, Data: []byte("one")},
		&natsgo.Msg{Subject: "proxy.headers.other", Header: natsgo.Header{"Envoy-Test": {"other"}}, Data: []byte("other")},
		&natsgo.Msg{Subject: "proxy.headers.kept.reply", Reply: "proxy.headers.inbox", Header: natsgo.Header{"Envoy-Test": {"two", "lines"}}, Data: []byte("two")},
		&natsgo.Msg{Subject: "proxy.headers.kept.plain", Data: []byte("HPUB proxy.headers.kept.inside 12 15\r\nNATS/1.0\r\n\r\nnot\r\n")},
		&natsgo.Msg{Subject: "proxy.headers.kept.large", Header: natsgo.Header{"Envoy-Test": {large}}, Data: []byte("three")},
	)
	publishAll(t, second, &natsgo.Msg{Subject: "proxy.headers.kept.second", Header: natsgo.Header{"Envoy-Test": {"second"}}, Data: []byte("four")})
	want := []Publish{
		{Subject: "proxy.headers.kept.one", Header: []byte("NATS/1.0\r\nEnvoy-Test: one\r\n\r\n")},
		{Subject: "proxy.headers.kept.reply", Header: []byte("NATS/1.0\r\nEnvoy-Test: two\r\nEnvoy-Test: lines\r\n\r\n")},
		{Subject: "proxy.headers.kept.plain"},
		{Subject: "proxy.headers.kept.large", Header: []byte("NATS/1.0\r\nEnvoy-Test: " + large + "\r\n\r\n")},
		{Subject: "proxy.headers.kept.second", Header: []byte("NATS/1.0\r\nEnvoy-Test: second\r\n\r\n")},
	}
	got := recorded.Publishes()
	if !slices.EqualFunc(got, want, func(a, b Publish) bool { return a.Subject == b.Subject && bytes.Equal(a.Header, b.Header) }) {
		t.Fatalf("the proxy recorded %q, want each publish under the prefix with its header block, in order: %q", got, want)
	}
}

// connectThroughProxy is a client of the proxy's server through the proxy, closed when the test
// ends. Its connect sends no publish, so every subject the proxy records is the test's own.
func connectThroughProxy(t *testing.T, proxy *Proxy) *natsgo.Conn {
	t.Helper()
	conn, err := AwaitConnectSeed(t, proxy.URL(), "")
	if err != nil {
		t.Fatalf("connect through the proxy at %s: %v", proxy.URL(), err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// publishAll publishes each of msgs on conn, in order, and returns once the server has answered
// the flush after them: the server reads a connection's operations in order, so every publish has
// crossed the proxy by then.
func publishAll(t *testing.T, conn *natsgo.Conn, msgs ...*natsgo.Msg) {
	t.Helper()
	for _, msg := range msgs {
		if err := conn.PublishMsg(msg); err != nil {
			t.Fatalf("publish on %s: %v", msg.Subject, err)
		}
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the publishes: %v", err)
	}
}
