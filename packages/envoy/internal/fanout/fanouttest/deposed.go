//go:build unix

package fanouttest

import (
	"encoding/json"
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// The reads a test answers as a deposed stream leader or a failed load answers them
// (testnats.Proxy.StaleAnswers, testnats.Proxy.NoMessageAnswers): fan-out's leader reads are
// stream message gets, each a request on MessageGet(stream) whose body bus.Client writes with
// encoding/json, so a filter's > is \u003e in it, and a body below names one request exactly.

// StateStream is envoy_fanout's stream.
const StateStream = "KV_" + topology.FanoutStateBucket

// StateSubject is key's subject in envoy_fanout.
func StateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// MessageGet is the subject of a stream message get of stream.
func MessageGet(stream string) string { return "$JS.API.STREAM.MSG.GET." + stream }

// NextRead is the body of fan-out's read of the first message at or after seq on filter
// (bus.Client.NextBySubject).
func NextRead(seq uint64, filter string) string {
	return body(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{seq, filter})
}

// LastRead is the body of fan-out's read of the newest message on subject
// (bus.Client.LastBySubject).
func LastRead(subject string) string {
	return body(struct {
		LastFor string `json:"last_by_subj"`
	}{subject})
}

// SeqRead is the body of fan-out's read of the message at seq (bus.Client.MessageAt).
func SeqRead(seq uint64) string {
	return body(struct {
		Seq uint64 `json:"seq"`
	}{seq})
}

func body(request any) string {
	out, err := json.Marshal(request)
	if err != nil {
		panic(err)
	}
	return string(out)
}

// StateReadOf is the body of fan-out's takeover read of envoy_fanout that returns the message at
// seq (store.ReadState): the read of the stream's message at or after the sequence after the
// message before seq, as the takeover finds the stream, read at its leader through leader now. The
// takeover finds the stream as it is now below seq, since no former owner's batch lands after it,
// but for the keys of rewritten, whose messages it replaces before it reads (the owner key it
// writes, and the checkpoint it witnesses), each of which the bucket keeps one message of.
func StateReadOf(t testing.TB, leader *bus.Client, seq uint64, rewritten ...string) string {
	t.Helper()
	all := StateSubject(">")
	from := uint64(1)
	for next := uint64(1); ; {
		msg, err := leader.NextBySubject(testnats.Context(t), StateStream, all, next)
		if err != nil {
			t.Fatalf("read %s from %d at the leader: %v", StateStream, next, err)
		}
		if msg.Sequence >= seq {
			if msg.Sequence != seq {
				t.Fatalf("%s holds no message at %d", StateStream, seq)
			}
			return NextRead(from, all)
		}
		next = msg.Sequence + 1
		if !slices.ContainsFunc(rewritten, func(key string) bool { return msg.Subject == StateSubject(key) }) {
			from = next
		}
	}
}

// RequireReplaced fails t unless replaced has put its answer in place of the server's by the time
// the test's wait ends (testnats.ReplacedAnswers.Replaced), which names.
func RequireReplaced(t testing.TB, which string, replaced *testnats.ReplacedAnswers) {
	t.Helper()
	testwait.Receive(t, "the proxy to answer "+which+" as the test chose", replaced.Replaced())
}

// DamageAlert is the stream and the sequence the first Error record of records names, the alert of
// an owner that a record it cannot load stops (store.DamagedError), and false where none does.
func DamageAlert(records []slog.Record) (stream string, seq uint64, ok bool) {
	for _, record := range records {
		if record.Level != slog.LevelError {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "stream":
				stream = attr.Value.String()
			case "seq":
				seq = attr.Value.Uint64()
			}
			return true
		})
		if stream != "" {
			return stream, seq, true
		}
	}
	return "", 0, false
}
