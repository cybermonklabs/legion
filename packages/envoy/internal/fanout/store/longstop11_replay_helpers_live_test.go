//go:build natslive

package store

import (
	"bytes"
	"errors"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestLongStop11FrontierSplicePreservesOtherBytes(t *testing.T) {
	for _, row := range []struct{ raw, want string }{
		{`{"ends_frontier_at":"t", "future" : [ 1, {"ends_frontier_at":2} ],"seq":7}`, `{ "future" : [ 1, {"ends_frontier_at":2} ],"seq":7}`},
		{`{"seq":7, "ends_frontier_at" : "t", "future" : {"x":true}}`, `{"seq":7,  "future" : {"x":true}}`},
		{`{"seq":7 , "ends_frontier_at":"t" }`, `{"seq":7  }`},
		{`{ "ends_frontier_at":"t" }`, `{  }`},
	} {
		got, err := ls11ReplayRemoveFrontier([]byte(row.raw))
		if err != nil || !bytes.Equal(got, []byte(row.want)) {
			t.Errorf("splice %s = %s, %v; want %s", row.raw, got, err, row.want)
		}
	}
	for _, raw := range []string{`{}`, `{"nested":{"ends_frontier_at":1}}`, `{"ends_frontier_at":1,"ends_frontier_at":2}`, `{"ends_frontier_at":`, `[]`} {
		if _, err := ls11ReplayRemoveFrontier([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestLongStop11RoomSplicePreservesConfigurationBytes(t *testing.T) {
	got, err := ls11ReplayReplaceTopLevel([]byte(" {\n\"max_bytes\" : 42, \"future\" : [ 1, 2 ] } "), "max_bytes", []byte("105"))
	want := " {\n\"max_bytes\" : 105, \"future\" : [ 1, 2 ] } "
	if err != nil || string(got) != want {
		t.Fatalf("room splice = %q, %v; want %q", got, err, want)
	}
}

func TestLongStop11AdmissionClassificationRequiresActualCapacityRefusal(t *testing.T) {
	old := "01234567890123456789012345678901"
	fresh := "11234567890123456789012345678901"
	raw := []testnats.Publish{{Header: []byte("NATS/1.0\r\nNats-Batch-Id: " + fresh + "\r\n\r\n")}}
	for _, row := range []struct {
		code              int
		description, want string
	}{
		{10077, "maximum bytes exceeded", "maximum-bytes refusal"},
		{10077, "storage unavailable", "other storage refusal"},
		{10071, "wrong last sequence", "wrong revision"},
		{10164, "wrong last sequence", "wrong revision"},
		{10176, "incomplete batch", "incomplete batch"},
		{10008, "unavailable", "other server refusal"},
	} {
		api := &jetstream.APIError{Code: 400, ErrorCode: jetstream.ErrorCode(row.code), Description: row.description}
		body := []byte(`{"error":{"code":400,"err_code":` + strconv.Itoa(row.code) + `,"description":"` + row.description + `"}}`)
		got := ls11ReplayOutcome(api, 0, []testnats.Answer{{Data: body}}, old, 1, raw)
		if got != row.want {
			t.Errorf("code %d %q = %s; want %s", row.code, row.description, got, row.want)
		}
	}
	if got := ls11ReplayOutcome(errors.New("no response"), 0, nil, old, 1, raw); got != "unanswered or ambiguous terminal response" {
		t.Fatalf("unanswered outcome = %s", got)
	}
}

func TestLongStop11ReplayRequiresExactCapturedExchanges(t *testing.T) {
	for _, name := range []string{"exact", "missing request", "duplicate reply", "header mismatch", "body mismatch", "reply summary mismatch", "replyless request", "commit before opening reply", "transport status", "nonempty opening"} {
		t.Run(name, func(t *testing.T) {
			terminal := testnats.Answer{Data: []byte(`{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`)}
			entries := []ls11ReplayEntry{
				{Subject: stateSubject("context.0.a"), Header: []byte("NATS/1.0\r\nNats-Batch-Sequence: 1\r\n\r\n"), Data: []byte("context")},
				{Subject: stateSubject("authority.0.a"), Header: []byte("NATS/1.0\r\nNats-Batch-Sequence: 2\r\n\r\n"), Data: []byte("authority")},
				{Subject: stateSubject("checkpoint.0"), Header: []byte("NATS/1.0\r\nNats-Batch-Sequence: 3\r\nNats-Batch-Commit: 1\r\n\r\n"), Data: []byte("checkpoint")},
			}
			entries[0].Exchange = &ls11ReplayExchange{Subject: entries[0].Subject, Header: entries[0].Header, Data: entries[0].Data, Wrote: 0, Replies: []ls11ReplayReply{{Read: 1}}}
			entries[2].Exchange = &ls11ReplayExchange{Subject: entries[2].Subject, Header: entries[2].Header, Data: entries[2].Data, Wrote: 2, Replies: []ls11ReplayReply{{Data: terminal.Data, Read: 3}}}
			opening, commits := []testnats.Answer{{}}, []testnats.Answer{terminal}
			switch name {
			case "missing request":
				entries[2].Exchange = nil
			case "duplicate reply":
				entries[2].Exchange.Replies = append(entries[2].Exchange.Replies, entries[2].Exchange.Replies[0])
			case "header mismatch":
				entries[2].Exchange.Header = []byte("another raw header")
			case "body mismatch":
				entries[2].Exchange.Data = []byte("another checkpoint")
			case "reply summary mismatch":
				commits[0].Data = []byte("another response")
			case "replyless request":
				entries[1].Exchange = entries[0].Exchange
			case "commit before opening reply":
				entries[2].Exchange.Wrote = 1
			case "transport status":
				entries[2].Exchange.Replies[0].Status = "NATS/1.0 503"
			case "nonempty opening":
				entries[0].Exchange.Replies[0].Data = []byte("not an empty acknowledgement")
				opening[0].Data = entries[0].Exchange.Replies[0].Data
			}
			err := ls11ReplayCapturedExchanges(ls11ReplayBatch{Entries: entries, FirstAnswers: opening, CommitAnswers: commits})
			if (err == nil) != (name == "exact") {
				t.Fatalf("captured exchange validation = %v", err)
			}
		})
	}
}
