//go:build natslive

package markcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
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

func ls11RetryFixture(t *testing.T, members, attempts int) ls11RetryBoundary {
	t.Helper()
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	frontier := at.Add(-time.Hour)
	owner := ls11Stored{Subject: ls11Prefix + "owner.0", Sequence: 19, Data: []byte(`{"term":2,"holder":"holder","phase":"active","copy_fence_seq":7,"mailbox_fence_seq":8}`), Time: at.Add(-time.Minute)}
	checkpoint := ls11Stored{Subject: ls11Prefix + "checkpoint.0", Sequence: 20, Data: []byte(`{"source_stream_id":"source","source_seq":20,"mailbox_stream_id":"mailboxes","ends_frontier_at":"2026-12-25T23:00:00Z"}`), Time: at.Add(-time.Second)}
	boundary := ls11RetryBoundary{
		Holder: "holder", FirstSource: 21, Frontier: frontier,
		Before:     ls11Baseline{At: at, Leader: "leader", Created: at.Add(-time.Hour), Messages: []ls11Stored{owner, checkpoint}},
		Writer:     ls11WriterEvidence{Server: "server", Client: 9, Connections: 1},
		Observer:   ls11ConnectionEvidence{Server: "server", Client: 10, Connections: 1},
		RoutedFrom: fanouttest.SocketBarrier{Conn: 1, Wrote: 0, Read: 1, WroteAt: at.Add(-time.Second), ReadAt: at.Add(-time.Second), ReceivedBytes: 10},
	}
	ls11FixtureTotals(&boundary.Before)
	position, received := 2, 10
	for attempt := range attempts {
		id := "attempt-" + strconv.Itoa(attempt)
		batch := ls11CompleteFixture(t)
		batch.ID = id
		if members == 1 {
			batch.Entries = batch.Entries[len(batch.Entries)-1:]
		}
		for i := range batch.Entries {
			entry := &batch.Entries[i]
			entry.Batch, entry.Ordinal = id, i+1
			entry.Header = bytes.ReplaceAll(entry.Header, []byte("01234567890123456789012345678901"), []byte(id))
			entry.Header = bytes.ReplaceAll(entry.Header, []byte("Nats-Batch-Sequence: 4"), []byte("Nats-Batch-Sequence: "+strconv.Itoa(i+1)))
			entry.Data = bytes.ReplaceAll(entry.Data, []byte(`"2026-12-26T00:00:00Z"`), []byte(`"2026-12-25T23:00:00Z"`))
			entry.Data = bytes.ReplaceAll(entry.Data, []byte(`"source_seq":21`), []byte(`"source_seq":21,"mailbox_stream_id":"mailboxes"`))
			header, err := natsgo.DecodeHeadersMsg(entry.Header)
			if err != nil {
				t.Fatal(err)
			}
			if attempt%2 != 0 {
				lines := bytes.Split(entry.Header, []byte("\r\n"))
				lines[1], lines[2] = lines[2], lines[1]
				entry.Header = bytes.Join(lines, []byte("\r\n"))
			}
			publish := testnats.PublishEvidence{Publish: testnats.Publish{Subject: entry.Subject, Header: entry.Header}, Data: entry.Data, At: at.Add(time.Duration(position) * time.Millisecond)}
			entry.Server, entry.Client, entry.At = boundary.Writer.Server, boundary.Writer.Client, publish.At
			if i == 0 || i == len(batch.Entries)-1 {
				reply := []byte(nil)
				if i == len(batch.Entries)-1 {
					reply = []byte(`{"stream":"KV_envoy_fanout","seq":0,"error":{"code":503,"err_code":10077,"description":"maximum bytes exceeded"}}`)
				}
				exchange := fanouttest.Exchange{Subject: entry.Subject, Header: entry.Header, Data: entry.Data, Wrote: position, WroteAt: publish.At,
					Replies: []fanouttest.Reply{{Data: reply, Read: position + 1, ReadAt: publish.At.Add(time.Millisecond)}}}
				entry.Exchange, entry.ExpectsReply = &exchange, true
				entry.Replies = []testnats.Answer{{Data: reply}}
				publish.Reply = "reply." + id + "." + strconv.Itoa(i)
				publish.Replies = entry.Replies
				boundary.Writer.Exchanges = append(boundary.Writer.Exchanges, exchange)
				position += 2
				if i == 0 {
					batch.FirstAnswers = entry.Replies
				}
				if i == len(batch.Entries)-1 {
					batch.CommitAnswers = entry.Replies
				}
			}
			boundary.Writer.Publishes = append(boundary.Writer.Publishes, publish)
			boundary.Writer.Ingress = append(boundary.Writer.Ingress, testnats.IngressPublish{Server: entry.Server, Client: entry.Client, At: entry.At, Subject: entry.Subject, Header: header, Data: entry.Data})
			received += 100
			routedHeader := append(bytes.Clone(entry.Header[:len(entry.Header)-2]), []byte("Nats-Request-Info: {\"acc\":\"FANOUT\",\"rtt\":123}\r\n\r\n")...)
			boundary.Routed = append(boundary.Routed, fanouttest.SocketDelivery{Conn: 1, Subject: entry.Subject, Header: routedHeader, Data: entry.Data, Read: position, ReadAt: at.Add(time.Duration(position) * time.Millisecond), End: received})
		}
		batch.Disposition = "answered checkpoint commit"
		if attempt == 0 {
			boundary.Held = batch
			boundary.Held.Entries = append([]ls11Entry(nil), batch.Entries...)
			last := &boundary.Held.Entries[len(batch.Entries)-1]
			exchange := *last.Exchange
			exchange.Replies = nil
			last.Exchange, last.Replies = &exchange, nil
			last.Server, last.Client, last.At = "", 0, time.Time{}
			boundary.Held.CommitAnswers = nil
			boundary.HeldThrough = exchange.Wrote + 1
			boundary.PublishHeld = len(boundary.Writer.Publishes)
		}
		index := fanouttest.Exchange{Subject: "$JS.API.STREAM.INFO." + ls11Stream, Data: []byte(`{"subjects_filter":"$KV.envoy_fanout.owner.0"}`), Wrote: position, WroteAt: at.Add(time.Duration(position) * time.Millisecond),
			Replies: []fanouttest.Reply{{Read: position + 1, ReadAt: at.Add(time.Duration(position+1) * time.Millisecond), Data: []byte(`{"cluster":{"leader":"leader","replicas":[{"name":"follower"}]},"state":{"last_seq":20,"subjects":{"$KV.envoy_fanout.owner.0":1}}}`)}}}
		read := fanouttest.Exchange{Subject: "$JS.API.STREAM.MSG.GET." + ls11Stream, Data: []byte(`{"last_by_subj":"$KV.envoy_fanout.owner.0"}`), Wrote: position + 2, WroteAt: at.Add(time.Duration(position+2) * time.Millisecond)}
		raw, err := json.Marshal(struct {
			Message ls11Stored `json:"message"`
		}{owner})
		if err != nil {
			t.Fatal(err)
		}
		read.Replies = []fanouttest.Reply{{Data: raw, Read: position + 3, ReadAt: at.Add(time.Duration(position+3) * time.Millisecond)}}
		boundary.Writer.Exchanges = append(boundary.Writer.Exchanges, index, read)
		position += 4
	}
	boundary.PausedThrough, boundary.PausedAt = position, at.Add(time.Duration(position)*time.Millisecond)
	boundary.WriterBarrier = fanouttest.SocketBarrier{Conn: 1, Wrote: position, Read: position + 1, WroteAt: boundary.PausedAt, ReadAt: boundary.PausedAt.Add(time.Millisecond), ReceivedBytes: 1000}
	boundary.RoutedThrough = fanouttest.SocketBarrier{Conn: 1, Wrote: position + 2, Read: position + 3, WroteAt: boundary.PausedAt.Add(2 * time.Millisecond), ReadAt: boundary.PausedAt.Add(3 * time.Millisecond), ReceivedBytes: received + 10}
	armed := ls11CommitPoint{Mark: 2, At: at.Add(2 * time.Millisecond)}
	returned := ls11CommitPoint{Mark: position, At: boundary.PausedAt}
	boundary.Gate = ls11CommitLedger{
		State: "closed", Armed: &armed, Selected: 2,
		Invocations: []ls11CommitInvocation{
			{ID: 1, Admission: "unarmed", Entered: ls11CommitPoint{Mark: 0, At: at.Add(-time.Second)}, Returns: []ls11CommitReturn{{ls11CommitPoint: armed}}},
			{ID: 2, Admission: "selected", Entered: armed, Returns: []ls11CommitReturn{{ls11CommitPoint: returned, Error: "unavailable", Unavailable: true}}},
			{ID: 3, Admission: "refused", Refusal: ls11CommitGateRefused.Error(), Entered: returned},
		},
	}
	return boundary
}

func TestLongStop11FullRetryFamilyCompleteOperation(t *testing.T) {
	for _, members := range []int{1, 4} {
		for _, attempts := range []int{1, 3} {
			t.Run(strconv.Itoa(members)+" members "+strconv.Itoa(attempts)+" attempts", func(t *testing.T) {
				boundary := ls11RetryFixture(t, members, attempts)
				operation, err := ls11RetryFamily(boundary)
				if err != nil || len(operation.Attempts) != attempts {
					t.Fatalf("complete refused operation: attempts=%d, want %d: %v", len(operation.Attempts), attempts, err)
				}
				for _, attempt := range operation.Attempts {
					if len(attempt.Batch.Entries) != members || len(attempt.Routed) != members || attempt.OwnerRead.Subject != "$JS.API.STREAM.MSG.GET."+ls11Stream || len(attempt.OwnerRead.Replies) != 1 {
						t.Fatalf("operation lost complete members, routed bytes or final own-key read: %+v", attempt)
					}
				}
			})
		}
	}
	t.Run("with prior settled prefix", func(t *testing.T) {
		boundary := ls11RetryFixture(t, 4, 3)
		priorHeader := []byte("NATS/1.0\r\nNats-Batch-Id: prior\r\nNats-Batch-Sequence: 1\r\nNats-Batch-Commit: 1\r\n\r\n")
		parsed, err := natsgo.DecodeHeadersMsg(priorHeader)
		if err != nil {
			t.Fatal(err)
		}
		priorAt := boundary.Before.At.Add(-5 * time.Second)
		priorReply := []byte(`{"stream":"KV_envoy_fanout","seq":20,"batch":"prior","count":1}`)
		priorPub := testnats.PublishEvidence{Publish: testnats.Publish{Subject: ls11Prefix + "checkpoint.0", Header: priorHeader}, Data: []byte("prior"), Reply: "reply.prior", At: priorAt, Replies: []testnats.Answer{{Data: priorReply}}}
		priorIngress := testnats.IngressPublish{Server: boundary.Writer.Server, Client: boundary.Writer.Client, At: priorAt, Subject: priorPub.Subject, Header: parsed, Data: priorPub.Data}
		priorExchange := fanouttest.Exchange{Subject: priorPub.Subject, Header: priorHeader, Data: priorPub.Data, Wrote: 0, WroteAt: priorAt, Replies: []fanouttest.Reply{{Data: priorReply, Read: 1, ReadAt: priorAt.Add(time.Millisecond)}}}
		priorRouted := fanouttest.SocketDelivery{Conn: 1, Subject: ls11Prefix + "filler.0", Data: []byte("fill"), Read: 0, ReadAt: priorAt, End: 5}
		boundary.Writer.Publishes = append([]testnats.PublishEvidence{priorPub}, boundary.Writer.Publishes...)
		boundary.Writer.Ingress = append([]testnats.IngressPublish{priorIngress}, boundary.Writer.Ingress...)
		boundary.Writer.Exchanges = append([]fanouttest.Exchange{priorExchange}, boundary.Writer.Exchanges...)
		boundary.Routed = append([]fanouttest.SocketDelivery{priorRouted}, boundary.Routed...)
		boundary.PublishFrom++
		boundary.PublishHeld++
		operation, err := ls11RetryFamily(boundary)
		if err != nil || len(operation.Attempts) != 3 {
			t.Fatalf("operation with prior settled prefix: attempts=%d: %v", len(operation.Attempts), err)
		}
	})
}

func TestLongStop11FullRetryFamilyRejectsUnprovedOperation(t *testing.T) {
	for _, name := range []string{
		"unrelated same-body invocation", "attempt after pause", "unanswered tail", "unrelated same-body routed", "early routed before start barrier",
		"wrong writer", "wrong revision", "wrong owner subject", "changed owner", "changed frontier", "changed interior",
		"extra raw", "duplicate raw", "omitted raw", "unordered raw", "unordered ingress", "wrong ingress body",
		"duplicate routed", "omitted routed", "unordered routed", "changed routed header", "unclosed prefix", "late routed outside prefix", "observer reconnect",
		"accepted", "wrong refusal", "wrong response stream", "missing reply", "duplicate reply", "early reply", "missing final own-key read", "early own-key read",
		"missing index", "wrong index leader", "missing indexed owner", "wrong read revision", "wrong read process", "partial retry batch", "post-cut work", "writer reconnect",
		"unanchored held member", "held commit already answered", "fabricated interior reply", "duplicate raw reply", "barrier before pause", "observer barrier before writer barrier",
	} {
		t.Run(name, func(t *testing.T) {
			b := ls11RetryFixture(t, 4, 3)
			terminal := 1
			rewriteMember := func(publishIndex int, header, data []byte) {
				parsed, err := natsgo.DecodeHeadersMsg(header)
				if err != nil {
					t.Fatal(err)
				}
				b.Writer.Publishes[publishIndex].Header, b.Writer.Publishes[publishIndex].Data = header, data
				b.Writer.Ingress[publishIndex].Header, b.Writer.Ingress[publishIndex].Data = parsed, data
				routedHeader := append(bytes.Clone(header[:len(header)-2]), []byte("Nats-Request-Info: {\"acc\":\"FANOUT\",\"rtt\":123}\r\n\r\n")...)
				b.Routed[publishIndex].Header, b.Routed[publishIndex].Data = routedHeader, data
				attempt, ordinal := publishIndex/4, publishIndex%4
				switch ordinal {
				case 0:
					b.Writer.Exchanges[attempt*4].Header, b.Writer.Exchanges[attempt*4].Data = header, data
				case 3:
					b.Writer.Exchanges[attempt*4+1].Header, b.Writer.Exchanges[attempt*4+1].Data = header, data
				}
			}
			switch name {
			case "unrelated same-body invocation":
				ls11RetrySplitInvocation(&b)
			case "attempt after pause":
				b.PausedThrough = b.Writer.Exchanges[7].Replies[0].Read + 1
			case "unanswered tail":
				b.PausedThrough = b.Writer.Exchanges[9].Replies[0].Read
			case "unrelated same-body routed":
				extra := b.Routed[len(b.Routed)-1]
				extra.Header = bytes.ReplaceAll(extra.Header, []byte("attempt-2"), []byte("unrelated"))
				extra.Read++
				extra.End++
				b.Routed = append(b.Routed, extra)
				b.RoutedThrough.ReceivedBytes = extra.End + 10
			case "early routed before start barrier":
				b.Routed[0].End = b.RoutedFrom.ReceivedBytes
			case "wrong writer":
				b.Writer.Ingress[4].Client++
			case "wrong revision":
				rewriteMember(4, bytes.ReplaceAll(b.Writer.Publishes[4].Header, []byte("Sequence: 19"), []byte("Sequence: 29")), b.Writer.Publishes[4].Data)
			case "wrong owner subject":
				rewriteMember(4, bytes.ReplaceAll(b.Writer.Publishes[4].Header, []byte("owner.0"), []byte("owner.1")), b.Writer.Publishes[4].Data)
			case "changed frontier":
				for _, idx := range []int{3, 7, 11} {
					rewriteMember(idx, b.Writer.Publishes[idx].Header, bytes.ReplaceAll(b.Writer.Publishes[idx].Data, []byte("23:00:00"), []byte("22:00:00")))
				}
				b.Held.Entries[3].Data = b.Writer.Publishes[3].Data
				b.Held.Entries[3].Exchange.Data = b.Writer.Publishes[3].Data
			case "changed interior":
				rewriteMember(5, b.Writer.Publishes[5].Header, []byte(`{"future":{"lost":[1,2]}}`))
			case "changed owner":
				b.Holder = "another-process"
			case "extra raw":
				p := b.Writer.Publishes[9]
				p.Header = bytes.ReplaceAll(p.Header, []byte("Sequence: 2"), []byte("Sequence: 5"))
				p.At = b.PausedAt
				header, err := natsgo.DecodeHeadersMsg(p.Header)
				if err != nil {
					t.Fatal(err)
				}
				b.Writer.Publishes = append(b.Writer.Publishes, p)
				b.Writer.Ingress = append(b.Writer.Ingress, testnats.IngressPublish{Server: b.Writer.Server, Client: b.Writer.Client, At: p.At, Subject: p.Subject, Header: header, Data: p.Data})
				d := b.Routed[len(b.Routed)-1]
				d.Subject, d.Data = p.Subject, p.Data
				d.Header = append(bytes.Clone(p.Header[:len(p.Header)-2]), []byte("Nats-Request-Info: {\"acc\":\"FANOUT\"}\r\n\r\n")...)
				d.End++
				b.Routed = append(b.Routed, d)
			case "duplicate raw":
				b.Writer.Publishes = slices.Insert(b.Writer.Publishes, 6, b.Writer.Publishes[5])
				b.Writer.Ingress = slices.Insert(b.Writer.Ingress, 6, b.Writer.Ingress[5])
			case "post-cut work":
				b.Writer.Ended, b.Writer.CutAt = true, b.PausedAt
			case "partial retry batch":
				b.Writer.Publishes = b.Writer.Publishes[:10]
				b.Writer.Ingress = b.Writer.Ingress[:10]
				b.Writer.Exchanges = b.Writer.Exchanges[:9]
				b.Routed = b.Routed[:10]
			case "omitted raw":
				b.Writer.Publishes = append(b.Writer.Publishes[:5], b.Writer.Publishes[6:]...)
				b.Writer.Ingress = append(b.Writer.Ingress[:5], b.Writer.Ingress[6:]...)
				b.Routed = append(b.Routed[:5], b.Routed[6:]...)
			case "unordered raw":
				b.Writer.Publishes[1], b.Writer.Publishes[2] = b.Writer.Publishes[2], b.Writer.Publishes[1]
			case "unordered ingress":
				b.Writer.Ingress[1], b.Writer.Ingress[2] = b.Writer.Ingress[2], b.Writer.Ingress[1]
			case "wrong ingress body":
				b.Writer.Ingress[1].Data = []byte("changed")
			case "duplicate routed":
				b.Routed = append(b.Routed, b.Routed[0])
			case "omitted routed":
				b.Routed = append(b.Routed[:1], b.Routed[2:]...)
			case "unordered routed":
				b.Routed[1], b.Routed[2] = b.Routed[2], b.Routed[1]
			case "changed routed header":
				b.Routed[1].Header = bytes.ReplaceAll(b.Routed[1].Header, []byte("Stream: "), []byte("Stream:  "))
			case "unclosed prefix":
				b.RoutedThrough = fanouttest.SocketBarrier{}
			case "late routed outside prefix":
				b.RoutedThrough.ReceivedBytes = b.Routed[len(b.Routed)-1].End - 1
			case "observer reconnect":
				b.Routed[1].Conn++
			case "accepted", "wrong refusal", "wrong response stream":
				r := &b.Writer.Exchanges[terminal].Replies[0]
				if name == "accepted" {
					r.Data = []byte(`{"stream":"KV_envoy_fanout","seq":24,"batch":"attempt-0","count":4}`)
				} else if name == "wrong refusal" {
					r.Data = bytes.ReplaceAll(r.Data, []byte("10077"), []byte("10008"))
				} else {
					r.Data = bytes.ReplaceAll(r.Data, []byte(ls11Stream), []byte("WRONG"))
				}
				b.Writer.Publishes[3].Replies[0].Data = r.Data
			case "missing reply":
				b.Writer.Exchanges[terminal].Replies = nil
			case "duplicate reply":
				e := &b.Writer.Exchanges[terminal]
				e.Replies = append(e.Replies, e.Replies[0])
			case "early reply":
				e := &b.Writer.Exchanges[terminal]
				e.Replies[0].Read = e.Wrote
			case "missing final own-key read":
				b.Writer.Exchanges = b.Writer.Exchanges[:len(b.Writer.Exchanges)-1]
			case "early own-key read":
				b.Writer.Exchanges[2].Wrote = b.Writer.Exchanges[terminal].Wrote
			case "missing index":
				b.Writer.Exchanges = append(b.Writer.Exchanges[:2], b.Writer.Exchanges[3:]...)
			case "wrong index leader":
				b.Writer.Exchanges[2].Replies[0].Data = bytes.ReplaceAll(b.Writer.Exchanges[2].Replies[0].Data, []byte(`"leader":"leader"`), []byte(`"leader":"other"`))
			case "missing indexed owner":
				b.Writer.Exchanges[2].Replies[0].Data = bytes.ReplaceAll(b.Writer.Exchanges[2].Replies[0].Data, []byte(`owner.0":1`), []byte(`owner.0":0`))
			case "wrong read revision":
				b.Writer.Exchanges[3].Replies[0].Data = bytes.ReplaceAll(b.Writer.Exchanges[3].Replies[0].Data, []byte(`"seq":19`), []byte(`"seq":29`))
			case "wrong read process":
				raw := bytes.ReplaceAll(b.Before.Messages[0].Data, []byte("holder"), []byte("other"))
				answer, err := json.Marshal(struct {
					Message ls11Stored `json:"message"`
				}{ls11Stored{Subject: b.Before.Messages[0].Subject, Sequence: 19, Data: raw, Time: b.Before.Messages[0].Time}})
				if err != nil {
					t.Fatal(err)
				}
				b.Writer.Exchanges[3].Replies[0].Data = answer
			case "writer reconnect":
				b.Writer.Reconnects++
			case "unanchored held member":
				b.Held.Entries[1].Data = []byte("unrelated")
			case "held commit already answered":
				b.Held.Entries[3].Exchange.Replies = b.Writer.Exchanges[terminal].Replies
			case "fabricated interior reply":
				b.Writer.Publishes[1].Reply = "fabricated"
			case "duplicate raw reply":
				p := &b.Writer.Publishes[3]
				p.Replies = append(p.Replies, p.Replies[0])
			case "barrier before pause":
				b.WriterBarrier.Wrote = b.PausedThrough - 1
			case "observer barrier before writer barrier":
				b.RoutedThrough.WroteAt = b.WriterBarrier.ReadAt.Add(-time.Nanosecond)
			}
			if _, err := ls11RetryFamily(b); err == nil {
				t.Fatal("accepted an operation without complete causal refusal evidence")
			}
		})
	}
}

func ls11RetrySplitInvocation(b *ls11RetryBoundary) {
	selected := &b.Gate.Invocations[1]
	var point ls11CommitPoint
	for _, exchange := range b.Writer.Exchanges {
		if exchange.Subject == "$JS.API.STREAM.MSG.GET."+ls11Stream {
			point = ls11CommitPoint{Mark: exchange.Replies[0].Read + 1, At: exchange.Replies[0].ReadAt.Add(time.Nanosecond)}
			break
		}
	}
	selected.Returns[0].ls11CommitPoint = point
	later := ls11CommitInvocation{ID: 3, Admission: "opened", Entered: point, Returns: []ls11CommitReturn{b.Gate.Invocations[1].Returns[0]}}
	later.Returns[0].ls11CommitPoint = b.Gate.Invocations[2].Entered
	b.Gate.Invocations = []ls11CommitInvocation{b.Gate.Invocations[0], *selected, later}
}

func TestLongStop11FullRetryFamilyInvocationLedger(t *testing.T) {
	t.Parallel()
	for _, members := range []int{1, 4} {
		for _, name := range []string{
			"two invocations same total attempts and body", "missing ledger", "missing selected entry", "late entry",
			"prior batch before held candidate", "early done", "absent done", "duplicate done", "late done",
			"write after return", "admitted later invocation", "refusal before selected return",
			"terminal success", "terminal stop", "terminal cancellation", "wrong partition", "unfinished pre-arm invocation",
			"duplicate invocation identity", "missing observer", "wrong observer server", "observer reconnect", "observer extra connection", "observer is writer",
		} {
			t.Run(strconv.Itoa(members)+" members/"+name, func(t *testing.T) {
				b := ls11RetryFixture(t, members, 3)
				if _, err := ls11RetryFamily(b); err != nil {
					t.Fatalf("unchanged complete operation: %v", err)
				}
				selected := &b.Gate.Invocations[1]
				lastRead := b.Writer.Exchanges[len(b.Writer.Exchanges)-1].Replies[0]
				switch name {
				case "two invocations same total attempts and body":
					ls11RetrySplitInvocation(&b)
				case "missing ledger":
					b.Gate = ls11CommitLedger{}
				case "missing selected entry":
					b.Gate.Invocations = append(b.Gate.Invocations[:1], b.Gate.Invocations[2:]...)
				case "late entry":
					selected.Entered.Mark = b.Held.Entries[0].Exchange.Wrote + 1
				case "prior batch before held candidate":
					b.Writer.Publishes = append([]testnats.PublishEvidence{{
						Publish: testnats.Publish{Subject: ls11Prefix + "checkpoint.0", Header: []byte("NATS/1.0\r\nNats-Batch-Id: prior\r\nNats-Batch-Sequence: 1\r\nNats-Batch-Commit: 1\r\n\r\n")},
						Reply:   "reply.prior", Data: []byte("prior"),
					}}, b.Writer.Publishes...)
					header, err := natsgo.DecodeHeadersMsg(b.Writer.Publishes[0].Header)
					if err != nil {
						t.Fatal(err)
					}
					b.Writer.Ingress = append([]testnats.IngressPublish{{Server: b.Writer.Server, Client: b.Writer.Client, At: b.Before.At, Subject: b.Writer.Publishes[0].Subject, Header: header, Data: []byte("prior")}}, b.Writer.Ingress...)
					b.Writer.Exchanges = append([]fanouttest.Exchange{{Subject: b.Writer.Publishes[0].Subject, Header: b.Writer.Publishes[0].Header, Data: []byte("prior"), Wrote: 0, Replies: []fanouttest.Reply{{Read: 1}}}}, b.Writer.Exchanges...)
					b.PublishFrom++
					b.PublishHeld++
					b.Gate.Invocations = b.Gate.Invocations[1:]
					b.Gate.Invocations[0].ID, b.Gate.Invocations[1].ID, b.Gate.Selected = 1, 2, 1
					b.Gate.Armed.Mark, b.Gate.Invocations[0].Entered.Mark = 0, 0
					b.Gate.Armed.At = b.Before.At.Add(-time.Second)
					b.Gate.Invocations[0].Entered.At = b.Gate.Armed.At
				case "early done":
					selected.Returns[0].Mark = lastRead.Read
				case "absent done":
					selected.Returns = nil
				case "duplicate done":
					selected.Returns = append(selected.Returns, selected.Returns[0])
				case "late done":
					selected.Returns[0].Mark = b.PausedThrough + 1
				case "write after return":
					selected.Returns[0].Mark = b.Writer.Exchanges[len(b.Writer.Exchanges)-4].Wrote
				case "admitted later invocation":
					b.Gate.Invocations[2].Admission, b.Gate.Invocations[2].Refusal = "opened", ""
					b.Gate.Invocations[2].Returns = []ls11CommitReturn{selected.Returns[0]}
				case "refusal before selected return":
					b.Gate.Invocations[2].Entered.Mark = selected.Returns[0].Mark - 1
				case "terminal success":
					selected.Returns[0].Error, selected.Returns[0].Unavailable = "", false
				case "terminal stop":
					selected.Returns[0].Stopped = true
				case "terminal cancellation":
					selected.Returns[0].Cancelled = true
				case "wrong partition":
					selected.Partition = 1
				case "unfinished pre-arm invocation":
					b.Gate.Invocations[0].Returns = nil
				case "duplicate invocation identity":
					b.Gate.Invocations[2].ID = selected.ID
				case "missing observer":
					b.Observer = ls11ConnectionEvidence{}
				case "wrong observer server":
					b.Observer.Server = "another-server"
				case "observer reconnect":
					b.Observer.Reconnects++
				case "observer extra connection":
					b.Observer.Connections++
				case "observer is writer":
					b.Observer.Client = b.Writer.Client
				}
				if _, err := ls11RetryFamily(b); err == nil {
					t.Fatal("accepted an operation without its own complete invocation and observer evidence")
				}
			})
		}
	}
}

func TestLongStop11FullRetryFamilyOpenTickerTail(t *testing.T) {
	t.Parallel()
	for _, members := range []int{1, 4} {
		for _, name := range []string{"complete", "closed gate", "changed saved prefix", "selected identity reused", "absent done", "stopped", "reused batch ID", "changed pending body", "terminal disagreement", "missing writes"} {
			t.Run(strconv.Itoa(members)+" members/"+name, func(t *testing.T) {
				boundary := ls11RetryFixture(t, members, 3)
				selected, err := ls11RetryFamily(boundary)
				if err != nil {
					t.Fatal(err)
				}
				writer := ls11RetryFixture(t, members, 4).Writer
				for i := len(boundary.Writer.Publishes); i < len(writer.Publishes); i++ {
					writer.Publishes[i].At = writer.Publishes[i].At.Add(10 * time.Millisecond)
					writer.Ingress[i].At = writer.Ingress[i].At.Add(10 * time.Millisecond)
				}
				for i := range writer.Exchanges {
					exchange := &writer.Exchanges[i]
					if exchange.Wrote < boundary.PausedThrough {
						continue
					}
					exchange.Wrote += 10
					exchange.WroteAt = exchange.WroteAt.Add(10 * time.Millisecond)
					for j := range exchange.Replies {
						exchange.Replies[j].Read += 10
						exchange.Replies[j].ReadAt = exchange.Replies[j].ReadAt.Add(10 * time.Millisecond)
					}
				}
				ledger := boundary.Gate
				ledger.Invocations = slices.Clone(ledger.Invocations)
				opened := ls11CommitPoint{Mark: boundary.PausedThrough + 4, At: boundary.RoutedThrough.ReadAt.Add(time.Millisecond)}
				entered := ls11CommitPoint{Mark: boundary.PausedThrough + 10, At: boundary.PausedAt.Add(10 * time.Millisecond)}
				last := writer.Exchanges[len(writer.Exchanges)-1].Replies[0]
				ledger.State, ledger.Opened = "open", &opened
				ledger.Invocations = append(ledger.Invocations, ls11CommitInvocation{
					ID: 4, Admission: "opened", Entered: entered,
					Returns: []ls11CommitReturn{{ls11CommitPoint: ls11CommitPoint{Mark: last.Read + 1, At: last.ReadAt.Add(time.Millisecond)}, Error: "unavailable", Unavailable: true}},
				})
				tail := &ledger.Invocations[len(ledger.Invocations)-1]
				switch name {
				case "closed gate":
					ledger.State, ledger.Opened = "closed", nil
				case "changed saved prefix":
					ledger.Invocations[0].Admission = "changed"
				case "selected identity reused":
					tail.ID = ledger.Selected
				case "absent done":
					tail.Returns = nil
				case "stopped":
					tail.Returns[0].Stopped = true
				case "reused batch ID":
					for i := len(boundary.Writer.Publishes); i < len(writer.Publishes); i++ {
						writer.Publishes[i].Header = bytes.ReplaceAll(writer.Publishes[i].Header, []byte("attempt-3"), []byte("attempt-0"))
						writer.Ingress[i].Header, err = natsgo.DecodeHeadersMsg(writer.Publishes[i].Header)
						if err != nil {
							t.Fatal(err)
						}
					}
					for i := range writer.Exchanges {
						if writer.Exchanges[i].Wrote >= entered.Mark {
							writer.Exchanges[i].Header = bytes.ReplaceAll(writer.Exchanges[i].Header, []byte("attempt-3"), []byte("attempt-0"))
						}
					}
				case "changed pending body":
					index := len(writer.Publishes) - 1
					writer.Publishes[index].Data = bytes.ReplaceAll(writer.Publishes[index].Data, []byte(`"source_seq":21`), []byte(`"source_seq":22`))
					writer.Ingress[index].Data = writer.Publishes[index].Data
					for i := range writer.Exchanges {
						if writer.Exchanges[i].Wrote >= entered.Mark && writer.Exchanges[i].Subject == ls11Prefix+"checkpoint.0" {
							writer.Exchanges[i].Data = writer.Publishes[index].Data
						}
					}
				case "terminal disagreement":
					tail.Returns[0].Error, tail.Returns[0].Unavailable = "", false
				case "missing writes":
					writer = boundary.Writer
				}
				got, err := ls11RetryTail(boundary, selected, ledger, writer)
				if name != "complete" {
					if err == nil {
						t.Fatal("accepted a tail without a distinct real invocation and its own outcome")
					}
					return
				}
				if err != nil || len(got.Batches) != 1 || len(got.Outcomes) != 1 || got.Outcomes[0] != "maximum-bytes refusal" || got.Invocation.ID == ledger.Selected {
					t.Fatalf("complete real ticker tail: %+v, %v", got, err)
				}
			})
		}
	}
}
