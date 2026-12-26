//go:build natslive

package testnats

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// A stream info through the proxy that a RewriteAnswers matches reaches its client as the rewrite
// returned it, here the server's answer with its ts an hour later, on the server's own reply
// subject, while the server's own answer, which a RecordAnswers keeps, is the one the rewrite was
// given. An info whose request the rewrite does not match, another stream's info, and an info after
// Release reach the client as the server answered them, byte for byte.
func TestAnAnswerThroughTheProxyIsRewrittenAsItCrosses(t *testing.T) {
	uri := URL(t)
	proxy := StartProxy(t, uri)
	const stream, other = "PROXY_REWRITE_INFO", "PROXY_REWRITE_OTHER"
	writer := legacyJetStream(t, Connect(t, uri))
	for name, subjects := range map[string]string{stream: "proxy.rewrite.info.>", other: "proxy.rewrite.other.>"} {
		if _, err := writer.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{subjects}}); err != nil {
			t.Fatalf("create stream %s: %v", name, err)
		}
	}
	store(t, writer, "proxy.rewrite.info.a", "one", 1)
	conn := connectThroughProxy(t, proxy)
	filtered, plain := []byte(`{"subjects_filter":"proxy.rewrite.>"}`), []byte(`{}`)

	served := proxy.RecordAnswers("", "")
	rewrite := proxy.RewriteAnswers("$JS.API.STREAM.INFO."+stream, "subjects_filter", func(a Answer) Answer {
		a.Data = laterTS(t, a.Data, time.Hour)
		return a
	})
	answered := infoAnswer(t, conn, stream, filtered)
	server := servedAnswer(t, served, 1)
	if got, want := answerTS(t, answered), answerTS(t, server.Data).Add(time.Hour); !got.Equal(want) {
		t.Fatalf("the rewritten info answers ts %s, want the server's %s an hour later, %s", got, answerTS(t, server.Data), want)
	}
	var rewritten, original infoState
	decode(t, answered, &rewritten)
	decode(t, server.Data, &original)
	if rewritten != original || rewritten.State.Msgs != 1 {
		t.Fatalf("the rewritten info holds %+v, want the server's %+v with its one message", rewritten, original)
	}

	for i, read := range []struct {
		what   string
		stream string
		body   []byte
	}{
		{"an info whose request the rewrite does not match", stream, plain},
		{"another stream's info", other, filtered},
	} {
		answer := infoAnswer(t, conn, read.stream, read.body)
		if server := servedAnswer(t, served, 2+i); !bytes.Equal(answer, server.Data) {
			t.Fatalf("%s answers %s, want the server's own %s", read.what, answer, server.Data)
		}
	}
	if n := rewrite.Rewritten(); n != 1 {
		t.Fatalf("the rewrite rewrote %d answers, want 1", n)
	}

	rewrite.Release()
	answer := infoAnswer(t, conn, stream, filtered)
	if server := servedAnswer(t, served, 4); !bytes.Equal(answer, server.Data) {
		t.Fatalf("the info once the rewrite is released answers %s, want the server's own %s", answer, server.Data)
	}
	if n := rewrite.Rewritten(); n != 1 {
		t.Fatalf("the released rewrite rewrote %d answers, want still 1", n)
	}
}

// infoState is what TestAnAnswerThroughTheProxyIsRewrittenAsItCrosses compares of an info answer
// beside its ts.
type infoState struct {
	Config struct {
		Name string `json:"name"`
	} `json:"config"`
	Created time.Time `json:"created"`
	State   struct {
		Msgs    uint64 `json:"messages"`
		LastSeq uint64 `json:"last_seq"`
	} `json:"state"`
}

// infoAnswer is the payload of the answer conn gets to a STREAM.INFO of stream with body.
func infoAnswer(t *testing.T, conn *natsgo.Conn, stream string, body []byte) []byte {
	t.Helper()
	msg, err := conn.RequestWithContext(Context(t), "$JS.API.STREAM.INFO."+stream, body)
	if err != nil {
		t.Fatalf("request the info of %s: %v", stream, err)
	}
	return msg.Data
}

// answerTS is the ts of an info answer's payload.
func answerTS(t *testing.T, data []byte) time.Time {
	t.Helper()
	var answer struct {
		TS time.Time `json:"ts"`
	}
	decode(t, data, &answer)
	if answer.TS.IsZero() {
		t.Fatalf("the info answer %s holds no ts", data)
	}
	return answer.TS
}

// laterTS is data, an info answer's payload, with its ts by later. It runs on the proxy's relay,
// so it reports a payload it cannot rewrite with t.Errorf and passes it on unchanged.
func laterTS(t *testing.T, data []byte, later time.Duration) []byte {
	var fields map[string]json.RawMessage
	var answer struct {
		TS time.Time `json:"ts"`
	}
	if err := errors.Join(json.Unmarshal(data, &fields), json.Unmarshal(data, &answer)); err != nil || answer.TS.IsZero() {
		t.Errorf("the info answer %s holds no ts to rewrite: %v", data, err)
		return data
	}
	ts, err := json.Marshal(answer.TS.Add(later))
	if err != nil {
		t.Errorf("encode the later ts: %v", err)
		return data
	}
	fields["ts"] = ts
	out, err := json.Marshal(fields)
	if err != nil {
		t.Errorf("encode the rewritten answer: %v", err)
		return data
	}
	return out
}

func decode(t *testing.T, data []byte, into any) {
	t.Helper()
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
}
