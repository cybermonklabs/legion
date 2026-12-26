//go:build natslive

package markcheck

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ls11CompleteFixture(t *testing.T) ls11Batch {
	t.Helper()
	const id = "01234567890123456789012345678901"
	b := ls11Batch{ID: id}
	for i, key := range []string{"authority.0.a", "context.0.a", "context.0.b", "checkpoint.0"} {
		h := "NATS/1.0\r\nNats-Batch-Id: " + id + "\r\nNats-Batch-Sequence: " + string(rune('1'+i)) + "\r\nNats-Expected-Stream: KV_envoy_fanout\r\nNats-Expected-Last-Subject-Sequence: 19\r\nNats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.0\r\n"
		if i == 3 {
			h += "Nats-Batch-Commit: 1\r\n"
		}
		data := []byte(`{"future":{"keep":[1, 2]}}`)
		if i == 3 {
			data = []byte(`{"source_stream_id":"source","source_seq":21,"ends_frontier_at":"2026-12-26T00:00:00Z","future" : {"keep":[1, 2]}}`)
		}
		b.Entries = append(b.Entries, ls11Entry{Batch: id, Ordinal: i + 1, Subject: ls11Prefix + key, Header: []byte(h + "\r\n"), Data: data})
	}
	return b
}

func TestLongStop11FullInventoryAndOnlyFrontier(t *testing.T) {
	b := ls11CompleteFixture(t)
	full, without, err := ls11Admission(b, 19)
	if err != nil || full-without != 42 || without <= 0 {
		t.Fatalf("complete admission = %d / %d, %v; want an exact 42-byte frontier difference", full, without, err)
	}
	for _, name := range []string{"missing interior", "unknown interior", "wrong ordinal", "wrong owner", "wrong stream", "wrong batch", "extra commit", "no frontier", "duplicate field", "duplicate subject"} {
		t.Run(name, func(t *testing.T) {
			changed := ls11CompleteFixture(t)
			switch name {
			case "missing interior":
				changed.Entries = append(changed.Entries[:1], changed.Entries[2:]...)
			case "unknown interior":
				changed.Entries[1].Subject = ls11Prefix + "unknown.0.a"
			case "wrong ordinal":
				changed.Entries[1].Ordinal = 1
			case "wrong owner":
				changed.Entries[1].Header = bytes.ReplaceAll(changed.Entries[1].Header, []byte("Sequence: 19"), []byte("Sequence: 20"))
			case "wrong stream":
				changed.Entries[1].Header = bytes.ReplaceAll(changed.Entries[1].Header, []byte("Stream: KV_envoy_fanout"), []byte("Stream: OTHER"))
			case "wrong batch":
				changed.Entries[1].Batch = "another"
			case "extra commit":
				changed.Entries[1].Header = bytes.Replace(changed.Entries[1].Header, []byte("\r\n\r\n"), []byte("\r\nNats-Batch-Commit: 1\r\n\r\n"), 1)
			case "no frontier":
				changed.Entries[3].Data = []byte(`{"source_seq":21,"future":{"ends_frontier_at":"nested"}}`)
			case "duplicate field":
				changed.Entries[3].Data = []byte(`{"ends_frontier_at":1,"ends_frontier_at":2}`)
			case "duplicate subject":
				changed.Entries[1].Subject = changed.Entries[0].Subject
			}
			if _, _, err := ls11Admission(changed, 19); err == nil {
				t.Fatal("accepted an unproved complete candidate")
			}
		})
	}
}

func TestLongStop11FullRoomWindow(t *testing.T) {
	for _, row := range []struct {
		max                           int64
		used, full, without, inflight uint64
		ok                            bool
	}{
		{200, 100, 101, 100, 0, true},
		{200, 100, 100, 99, 0, false},
		{200, 101, 101, 100, 0, false},
		{200, 100, 101, 100, 1, false},
		{99, 100, 101, 100, 0, false},
		{-1, 100, 101, 100, 0, false},
	} {
		if err := ls11Window(row.max, row.used, row.full, row.without, row.inflight); (err == nil) != row.ok {
			t.Errorf("window %+v = %v", row, err)
		}
	}
}

func TestLongStop11FullOutcomeClassification(t *testing.T) {
	for _, row := range []struct{ body, want string }{
		{`{"stream":"KV_envoy_fanout","error":{"code":503,"err_code":10077,"description":"maximum bytes exceeded"}}`, "maximum-bytes refusal"},
		{`{"error":{"code":503,"err_code":10077,"description":"another failure"}}`, "other server refusal"},
		{`{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`, "other server refusal"},
		{`{"error":{"code":400,"err_code":10071,"description":"wrong sequence"}}`, "other server refusal"},
		{`{"error":{"code":503,"err_code":10008,"description":"unavailable"}}`, "other server refusal"},
		{`{"error":{"description":"maximum bytes exceeded"}}`, "unresolved"},
		{`{"stream":"KV_envoy_fanout","seq":9,"batch":"id","count":4}`, "admitted"},
		{`{"stream":"WRONG","seq":9,"batch":"id","count":4}`, "unresolved"},
		{`{"stream":"KV_envoy_fanout","seq":9,"batch":"other","count":4}`, "unresolved"},
		{`{"stream":"KV_envoy_fanout","seq":9,"batch":"id","count":3}`, "unresolved"},
		{`{"error":{"code":503,"err_code":10077,"description":"maximum bytes exceeded"},"seq":9}`, "unresolved"},
		{`{`, "unresolved"},
		{`{}`, "unresolved"},
	} {
		b := ls11CompleteFixture(t)
		b.ID = "id"
		ls11FixtureAnswers(&b, []byte(row.body))
		if got, _ := ls11Outcome(b); got != row.want {
			t.Errorf("%s = %s, want %s", row.body, got, row.want)
		}
	}
	for _, name := range []string{"missing pair", "duplicate response", "wrong data", "wrong header", "reply before request", "commit before opening", "transport status", "missing opening"} {
		t.Run(name, func(t *testing.T) {
			b := ls11CompleteFixture(t)
			ls11FixtureAnswers(&b, []byte(`{"stream":"KV_envoy_fanout","seq":14,"batch":"`+b.ID+`","count":4}`))
			last := &b.Entries[len(b.Entries)-1]
			switch name {
			case "missing pair":
				last.Exchange = nil
			case "duplicate response":
				last.Exchange.Replies = append(last.Exchange.Replies, last.Exchange.Replies[0])
			case "wrong data":
				last.Exchange.Data = []byte("different")
			case "wrong header":
				last.Exchange.Header = []byte("NATS/1.0\r\nFuture: changed\r\n\r\n")
			case "reply before request":
				last.Exchange.Replies[0].Read = last.Exchange.Wrote
			case "commit before opening":
				last.Exchange.Wrote = 1
			case "transport status":
				last.Exchange.Replies[0].Status = "NATS/1.0 503"
			case "missing opening":
				b.FirstAnswers = nil
			}
			if got, _ := ls11Outcome(b); got != "unresolved" {
				t.Fatalf("accepted %s as %s", name, got)
			}
		})
	}
}

func TestLongStop11FullCalibrationAccountsOverwrites(t *testing.T) {
	b := ls11CompleteFixture(t)
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	before := ls11Baseline{Leader: "leader", Created: at, Config: []byte(`{"max_msgs_per_subject":1,"storage":"file","discard":"new","allow_atomic":true}`), State: ls11State{Last: 10}}
	before.Messages = []ls11Stored{{Subject: b.Entries[0].Subject, Sequence: 10, Data: bytes.Repeat([]byte("x"), 4000), Time: at}}
	ls11FixtureTotals(&before)
	after := before
	after.Messages = nil
	for i, entry := range b.Entries {
		after.Messages = append(after.Messages, ls11Stored{Subject: entry.Subject, Sequence: uint64(11 + i), Header: entry.Header, Data: entry.Data, Time: at.Add(time.Second)})
	}
	after.State.Last = 14
	ls11FixtureTotals(&after)
	if err := ls11Calibrated(before, after, b, 14); err != nil {
		t.Fatal(err)
	}
	if after.State.Bytes >= before.State.Bytes {
		t.Fatal("fixture must replace a larger old value to expose net-delta accounting")
	}
	for _, name := range []string{"competing write", "missing interior", "changed extra field", "changed header", "partial sequence", "unaccounted bytes", "first time", "last time", "subject total", "deleted count", "lost state"} {
		t.Run(name, func(t *testing.T) {
			changed := after
			changed.Messages = append([]ls11Stored(nil), after.Messages...)
			switch name {
			case "competing write":
				changed.Messages = append(changed.Messages, ls11Stored{Subject: ls11Prefix + "other", Sequence: 15, Data: []byte("other"), Time: at})
				changed.State.Last = 15
			case "missing interior":
				changed.Messages = append(changed.Messages[:1], changed.Messages[2:]...)
			case "changed extra field":
				changed.Messages[1].Data = []byte(strings.ReplaceAll(string(changed.Messages[1].Data), "keep", "lost"))
			case "changed header":
				changed.Messages[1].Header = []byte("NATS/1.0\r\nFuture: changed\r\n\r\n")
			case "partial sequence":
				changed.State.Last = 13
			case "unaccounted bytes":
				changed.State.Bytes++
			case "first time":
				changed.State.FirstTime = changed.State.FirstTime.Add(time.Nanosecond)
			case "last time":
				changed.State.LastTime = changed.State.LastTime.Add(time.Nanosecond)
			case "subject total":
				changed.State.NumSubjects++
			case "deleted count":
				changed.State.NumDeleted++
			case "lost state":
				changed.State.Lost = []byte(`{"msgs":[12],"bytes":1}`)
			}
			if err := ls11Calibrated(before, changed, b, 14); err == nil {
				t.Fatal("accepted incomplete or competing calibration evidence")
			}
		})
	}
}

func TestLongStop11FullRejectsCompetingInflightWrites(t *testing.T) {
	const target = "target"
	batch := ls11CompleteFixture(t)
	ls11FixtureAnswers(&batch, []byte(`{"stream":"KV_envoy_fanout","seq":14,"batch":"`+batch.ID+`","count":4}`))
	publishes, exchanges := ls11FixturePublishes(batch)
	if got, err := ls11Inflight(publishes, exchanges, target); err != nil || got != 0 {
		t.Fatalf("settled complete batch has inflight=%d: %v", got, err)
	}
	if got, err := ls11Inflight(publishes[:2], exchanges[:1], target); err != nil || got == 0 {
		t.Fatalf("open interior batch lost its staged bytes: %d, %v", got, err)
	}
	for _, name := range []string{"missing terminal", "duplicate terminal", "reused reply", "unknown body", "noncapacity ambiguous"} {
		t.Run(name, func(t *testing.T) {
			p, e := ls11FixturePublishes(batch)
			switch name {
			case "missing terminal":
				e[1].Replies = nil
			case "duplicate terminal":
				e[1].Replies = append(e[1].Replies, e[1].Replies[0])
			case "reused reply":
				p[3].Reply = p[0].Reply
			case "unknown body":
				e[1].Replies[0].Data = []byte(`{}`)
			case "noncapacity ambiguous":
				e[1].Replies[0].Data = []byte(`{"error":{"code":503,"err_code":10008},"seq":7}`)
			}
			if _, err := ls11Inflight(p, e, target); err == nil {
				t.Fatal("accepted ambiguous competing evidence")
			}
		})
	}
}

func ls11FixtureAnswers(b *ls11Batch, terminal []byte) {
	for _, i := range []int{0, len(b.Entries) - 1} {
		entry := &b.Entries[i]
		data, wrote, read := []byte(nil), 0, 1
		if i == len(b.Entries)-1 {
			data, wrote, read = terminal, 3, 4
		}
		entry.ExpectsReply = true
		entry.Replies = []testnats.Answer{{Data: data}}
		entry.Exchange = &fanouttest.Exchange{Subject: entry.Subject, Header: entry.Header, Data: entry.Data, Wrote: wrote, Replies: []fanouttest.Reply{{Data: data, Read: read}}}
	}
	b.FirstAnswers = b.Entries[0].Replies
	b.CommitAnswers = b.Entries[len(b.Entries)-1].Replies
}

func ls11FixturePublishes(b ls11Batch) ([]testnats.PublishEvidence, []fanouttest.Exchange) {
	var publishes []testnats.PublishEvidence
	var exchanges []fanouttest.Exchange
	for _, entry := range b.Entries {
		p := testnats.PublishEvidence{Publish: testnats.Publish{Subject: entry.Subject, Header: entry.Header}, Data: entry.Data}
		if entry.Exchange != nil {
			p.Reply = "reply." + string(rune('0'+entry.Ordinal))
			e := *entry.Exchange
			e.Replies = append([]fanouttest.Reply(nil), e.Replies...)
			exchanges = append(exchanges, e)
		}
		publishes = append(publishes, p)
	}
	return publishes, exchanges
}

func TestLongStop11FullSourceStateEquality(t *testing.T) {
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	before := &jetstream.ConsumerInfo{Stream: "ENVOY_NOTIFICATIONS", Name: "source", Created: at, Delivered: jetstream.SequenceInfo{Stream: 12, Consumer: 3}, AckFloor: jetstream.SequenceInfo{Stream: 9, Consumer: 1}, NumAckPending: 2, NumPending: 1}
	after := *before
	after.TimeStamp = at.Add(time.Second)
	if !ls11SameSource(before, &after) {
		t.Fatal("observation timestamp changed the delivered/acknowledged state")
	}
	for _, name := range []string{"delivered", "acknowledged", "pending acknowledgements", "redelivery", "pending sources", "identity"} {
		t.Run(name, func(t *testing.T) {
			changed := after
			switch name {
			case "delivered":
				changed.Delivered.Stream++
			case "acknowledged":
				changed.AckFloor.Consumer++
			case "pending acknowledgements":
				changed.NumAckPending--
			case "redelivery":
				changed.NumRedelivered++
			case "pending sources":
				changed.NumPending--
			case "identity":
				changed.Created = at.Add(time.Second)
			}
			if ls11SameSource(before, &changed) {
				t.Fatal("accepted changed source state")
			}
		})
	}
}

func TestLongStop11FullCheckpointCensusCoversOverwrittenWriters(t *testing.T) {
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	frontier := at
	makeWriter := func(server string, client uint64, batchID string, seq uint64, checkpoint []byte, wroteAt time.Time) ls11WriterEvidence {
		w := ls11WriterEvidence{Server: server, Client: client}
		headers := [][]byte{
			[]byte("NATS/1.0\r\nNats-Batch-Id: " + batchID + "\r\nNats-Batch-Sequence: 1\r\n\r\n"),
			[]byte("NATS/1.0\r\nNats-Batch-Id: " + batchID + "\r\nNats-Batch-Sequence: 2\r\nNats-Batch-Commit: 1\r\n\r\n"),
		}
		subjects := []string{ls11Prefix + "checkpoint.0", ls11Prefix + "owner.0"}
		bodies := [][]byte{checkpoint, []byte(`{"phase":"active"}`)}
		terminal := []byte(`{"stream":"KV_envoy_fanout","seq":` + string(rune('0'+seq)) + `,"batch":"` + batchID + `","count":2}`)
		for i := range subjects {
			parsed, err := natsgo.DecodeHeadersMsg(headers[i])
			if err != nil {
				t.Fatal(err)
			}
			reply := []byte(nil)
			if i == 1 {
				reply = terminal
			}
			w.Publishes = append(w.Publishes, testnats.PublishEvidence{Publish: testnats.Publish{Subject: subjects[i], Header: headers[i]}, Data: bodies[i], Reply: "r." + string(rune('0'+i))})
			w.Ingress = append(w.Ingress, testnats.IngressPublish{Server: server, Client: client, At: wroteAt, Subject: subjects[i], Header: parsed, Data: bodies[i]})
			w.Exchanges = append(w.Exchanges, fanouttest.Exchange{Subject: subjects[i], Header: headers[i], Data: bodies[i], Wrote: i * 2, WroteAt: wroteAt, Replies: []fanouttest.Reply{{Data: reply, Read: i*2 + 1, ReadAt: wroteAt.Add(time.Millisecond)}}})
		}
		return w
	}
	good := []byte(`{"source_stream_id":"source","source_seq":5,"mailbox_stream_id":"mailboxes","ends_frontier_at":"2026-12-26T00:00:00Z"}`)
	moved := []byte(`{"source_stream_id":"source","source_seq":12,"mailbox_stream_id":"mailboxes","ends_frontier_at":"2026-12-26T00:00:00Z"}`)
	dropped := []byte(`{"source_stream_id":"source","source_seq":5,"mailbox_stream_id":"mailboxes"}`)
	writers := []ls11WriterEvidence{
		makeWriter("s1", 1, "b1", 2, good, at),
		makeWriter("s1", 2, "b2", 5, moved, at.Add(2*time.Second)),
	}
	records, err := ls11CheckpointCensus(writers)
	if err != nil || len(records) != 2 || records[0].Sequence != 1 || records[1].Sequence != 4 {
		t.Fatalf("census = %+v, %v", records, err)
	}
	if err := ls11HeldCheckpoints(records, frontier, 1, 4, at.Add(time.Second), 10); err != nil {
		t.Fatal(err)
	}
	if err := ls11HeldCheckpoints(records, frontier, 1, 4, at.Add(3*time.Second), 10); err == nil {
		t.Fatal("accepted constrained-source progress before room release")
	}
	bad := []ls11WriterEvidence{
		makeWriter("s1", 1, "b1", 2, good, at),
		makeWriter("s1", 2, "b2", 5, dropped, at.Add(2*time.Second)),
		makeWriter("s1", 3, "b3", 8, good, at.Add(3*time.Second)),
	}
	overwritten, err := ls11CheckpointCensus(bad)
	if err != nil {
		t.Fatal(err)
	}
	if err := ls11HeldCheckpoints(overwritten, frontier, 1, 7, at.Add(time.Second), 10); err == nil {
		t.Fatal("missed an overwritten frontier-dropping witness/early checkpoint")
	}
	crashed := makeWriter("s1", 1, "b1", 2, good, at)
	crashed.Ended, crashed.CutAt = true, at.Add(time.Second)
	crashed.Publishes = append(crashed.Publishes, testnats.PublishEvidence{Publish: testnats.Publish{Subject: ls11Prefix + "checkpoint.0"}, Reply: "after.cut", At: at.Add(2 * time.Second)})
	crashed.Exchanges = append(crashed.Exchanges, fanouttest.Exchange{Subject: ls11Prefix + "checkpoint.0", WroteAt: at.Add(2 * time.Second)})
	if _, err := ls11CheckpointCensus([]ls11WriterEvidence{crashed}); err != nil {
		t.Fatalf("cut-and-joined undelivered tail was treated as a refused write: %v", err)
	}
	crashed.Exchanges[len(crashed.Exchanges)-1].WroteAt = at
	if _, err := ls11CheckpointCensus([]ls11WriterEvidence{crashed}); err == nil {
		t.Fatal("unanswered pre-cut write was silently classified as undelivered")
	}
	missing := writers
	missing[0].Ingress = missing[0].Ingress[:1]
	if _, err := ls11CheckpointCensus(missing); err == nil {
		t.Fatal("accepted missing raw delivery in census")
	}
}

func TestLongStop11FullRoutedAdmissionAccountsImportHeaders(t *testing.T) {
	b := ls11CompleteFixture(t)
	var deliveries []fanouttest.SocketDelivery
	for i, entry := range b.Entries {
		header := append(bytes.Clone(entry.Header[:len(entry.Header)-2]), []byte("Nats-Request-Info: {\"acc\":\"FANOUT\",\"rtt\":123}\r\n\r\n")...)
		deliveries = append(deliveries, fanouttest.SocketDelivery{Conn: 1, Subject: entry.Subject, Header: header, Data: entry.Data, Read: i / 2})
	}
	joined, err := ls11RoutedBatch(b, deliveries)
	if err != nil {
		t.Fatal(err)
	}
	full, without, err := ls11RoutedAdmission(b, joined, 19)
	raw, rawWithout, rawErr := ls11Admission(b, 19)
	if err != nil || rawErr != nil || full <= raw || full-raw != without-rawWithout || full-without != 42 {
		t.Fatalf("routed=%d/%d raw=%d/%d: %v, %v", full, without, raw, rawWithout, err, rawErr)
	}
	for _, name := range []string{"omitted member", "duplicate member", "changed body", "changed extra header", "changed raw header bytes", "different connection", "reversed members", "missing request metadata", "unknown request metadata", "duplicate request metadata"} {
		t.Run(name, func(t *testing.T) {
			changed := append([]fanouttest.SocketDelivery(nil), deliveries...)
			switch name {
			case "omitted member":
				changed = append(changed[:1], changed[2:]...)
			case "duplicate member":
				changed = append(changed, changed[1])
			case "changed body":
				changed[1].Data = []byte(`{"future":{"lost":[1,2]}}`)
			case "changed extra header":
				changed[1].Header = bytes.Replace(changed[1].Header, []byte("Nats-Request-Info:"), []byte("Future: changed\r\nNats-Request-Info:"), 1)
			case "changed raw header bytes":
				changed[1].Header = bytes.Replace(changed[1].Header, []byte("Nats-Expected-Stream: "), []byte("Nats-Expected-Stream:  "), 1)
			case "different connection":
				changed[1].Conn = 2
			case "reversed members":
				changed[0], changed[1] = changed[1], changed[0]
			case "missing request metadata":
				changed[1].Header = b.Entries[1].Header
			case "unknown request metadata":
				changed[1].Header = bytes.Replace(changed[1].Header, []byte(`"rtt":123`), []byte(`"future":123`), 1)
			case "duplicate request metadata":
				changed[1].Header = bytes.Replace(changed[1].Header, []byte("\r\n\r\n"), []byte("\r\nNats-Request-Info: {\"acc\":\"FANOUT\"}\r\n\r\n"), 1)
			}
			if _, err := ls11RoutedBatch(b, changed); err == nil {
				t.Fatal("accepted unqualified routed admission evidence")
			}
		})
	}
}

func TestLongStop11FullPausesBeforeAnotherOwnerTurn(t *testing.T) {
	turns := &longStopTurns{calls: make(chan func(context.Context, *scan.Partition), 1)}
	committed, ownerResumed := make(chan struct{}), make(chan struct{})
	go func() {
		<-committed
		turns.turn(context.Background(), 0, nil)
		close(ownerResumed)
	}()
	release := ls11Pause(t, turns, func() { close(committed) })
	select {
	case <-ownerResumed:
		t.Fatal("the owner advanced past its queued post-commit boundary")
	default:
	}
	release()
	testwait.Receive(t, "the owner turn to resume after its observation", ownerResumed)
}
