package fanouttest

import (
	"encoding/base64"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestPairedReplyRejectsAmbiguousTransportAndNoncausalEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*Exchange)
	}{
		{"ambiguous reply subject", func(e *Exchange) { e.Ambiguous = true }},
		{"missing connection", func(e *Exchange) { e.Connection = 0 }},
		{"missing reply subject", func(e *Exchange) { e.ReplySubject = "" }},
		{"duplicate replies", func(e *Exchange) { e.Replies = append(e.Replies, e.Replies[0]) }},
		{"transport status", func(e *Exchange) { e.Replies[0].Status = "NATS/1.0 503 No Responders" }},
		{"raw transport status", func(e *Exchange) { e.Replies[0].Header = []byte("NATS/1.0 408 Request Timeout\r\n\r\n") }},
		{"reply at request write", func(e *Exchange) { e.Replies[0].Read = e.Wrote }},
		{"reply before request write", func(e *Exchange) { e.Replies[0].Read = e.Wrote - 1 }},
		{"reply time before request", func(e *Exchange) { e.WroteAt = time.Unix(2, 0); e.Replies[0].ReadAt = time.Unix(1, 0) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			exchange := evidenceRequest("$KV.envoy_fanout.checkpoint.0", "Nats-Expected-Stream: KV_envoy_fanout\r\n", nil, 10, 11, `{"stream":"KV_envoy_fanout","seq":101}`)
			row.change(&exchange)
			if _, err := PairedReply(exchange); err == nil {
				t.Fatal("ambiguous, transport-status or noncausal reply was accepted")
			}
			if _, err := AcceptedAck(exchange); err == nil {
				t.Fatal("invalid reply was accepted as a publish acknowledgement")
			}
		})
	}
	for _, reply := range []Reply{{Read: 11}, {Status: "NATS/1.0", Header: []byte("NATS/1.0\r\n\r\n"), Read: 11}} {
		exchange := Exchange{Subject: "request", Connection: 1, ReplySubject: "_INBOX.1", Wrote: 10, Replies: []Reply{reply}}
		if _, err := PairedReply(exchange); err != nil {
			t.Fatalf("ordinary causal paired reply was refused: %v", err)
		}
	}
}

func TestAcceptedAckRejectsUnrelatedStreamAndBatch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, header, ack string }{
		{"wrong stream", "Nats-Expected-Stream: KV_envoy_fanout\r\n", `{"stream":"OTHER","seq":101}`},
		{"unrelated batch", "", `{"stream":"KV_envoy_fanout","seq":101,"batch":"other","count":2}`},
		{"wrong batch", "Nats-Batch-Id: batch\r\nNats-Batch-Sequence: 2\r\nNats-Batch-Commit: 1\r\n", `{"stream":"KV_envoy_fanout","seq":101,"batch":"other","count":2}`},
		{"wrong count", "Nats-Batch-Id: batch\r\nNats-Batch-Sequence: 2\r\nNats-Batch-Commit: 1\r\n", `{"stream":"KV_envoy_fanout","seq":101,"batch":"batch","count":3}`},
		{"noncommit", "Nats-Batch-Id: batch\r\nNats-Batch-Sequence: 1\r\n", `{"stream":"KV_envoy_fanout","seq":101,"batch":"batch","count":1}`},
		{"no stream", "", `{"seq":101}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := AcceptedAck(evidenceRequest("subject", row.header, nil, 10, 11, row.ack)); err == nil {
				t.Fatal("unrelated acknowledgement was accepted")
			}
		})
	}
}

func TestCheckpointOwnerRevisionRequiresEveryAcknowledgedSameTermLink(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*AcquisitionEvidence, *[]Exchange, *Exchange)
		want   bool
	}{
		{"same term purge advances owner revision", func(*AcquisitionEvidence, *[]Exchange, *Exchange) {}, true},
		{"missing owner link", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			*publications = append((*publications)[:2], (*publications)[3:]...)
		}, false},
		{"missing batch member", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			*publications = append((*publications)[:1], (*publications)[2:]...)
		}, false},
		{"unknown checkpoint revision", func(_ *AcquisitionEvidence, _ *[]Exchange, checkpoint *Exchange) {
			checkpoint.Header = evidenceBlock(ownerCheckpointConditions(999))
		}, false},
		{"stale active revision", func(_ *AcquisitionEvidence, _ *[]Exchange, checkpoint *Exchange) {
			checkpoint.Header = evidenceBlock(ownerCheckpointConditions(100))
		}, false},
		{"checkpoint wrong connection", func(_ *AcquisitionEvidence, _ *[]Exchange, checkpoint *Exchange) { checkpoint.Connection = 2 }, false},
		{"checkpoint wrong owner subject", func(_ *AcquisitionEvidence, _ *[]Exchange, checkpoint *Exchange) {
			checkpoint.Header = evidenceBlock("Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Expected-Last-Subject-Sequence: 102\r\nNats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.1\r\nNats-Batch-Id: checkpoint\r\nNats-Batch-Sequence: 1\r\nNats-Batch-Commit: 1\r\n")
		}, false},
		{"checkpoint wrong state stream", func(_ *AcquisitionEvidence, _ *[]Exchange, checkpoint *Exchange) {
			checkpoint.Header = evidenceBlock("Nats-Expected-Stream: OTHER\r\nNats-Expected-Last-Subject-Sequence: 102\r\nNats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.0\r\nNats-Batch-Id: checkpoint\r\nNats-Batch-Sequence: 1\r\nNats-Batch-Commit: 1\r\n")
		}, false},
		{"checkpoint noncausal acknowledgement", func(_ *AcquisitionEvidence, _ *[]Exchange, checkpoint *Exchange) {
			checkpoint.Replies[0].Read = checkpoint.Wrote
		}, false},
		{"owner link wrong connection", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) { (*publications)[2].Connection = 2 }, false},
		{"owner link wrong prior condition", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			(*publications)[2].Header = evidenceBlock(ownerPurgeConditions(99))
		}, false},
		{"owner link wrong phase", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			(*publications)[2].Data = []byte(`{"term":2,"holder":"fanout-first","phase":"acquiring","copy_fence_seq":1,"mailbox_fence_seq":2}`)
		}, false},
		{"owner link wrong holder", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			(*publications)[2].Data = []byte(`{"term":2,"holder":"fanout-other","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
		}, false},
		{"owner acknowledgement wrong stream", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			(*publications)[2].Replies[0].Data = []byte(`{"stream":"OTHER","seq":102,"batch":"purge","count":2}`)
		}, false},
		{"later acquisition", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			(*publications)[2].Data = []byte(`{"term":3,"holder":"fanout-later","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
		}, false},
		{"noncausal owner ack", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			(*publications)[2].Replies[0].Read = 12
		}, false},
		{"owner ack after checkpoint", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			(*publications)[2].Replies[0].Read = 21
		}, false},
		{"owner transport reply", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			(*publications)[2].Replies[0].Status = "NATS/1.0 503"
		}, false},
		{"reordered owner link", func(_ *AcquisitionEvidence, publications *[]Exchange, _ *Exchange) {
			p := *publications
			p[1], p[2] = p[2], p[1]
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			acquisition, publications, checkpoint := ownerRevisionFixture()
			row.change(&acquisition, &publications, &checkpoint)
			chain, err := CheckpointOwnerRevision(publications, 0, acquisition, checkpoint)
			if (err == nil) != row.want {
				t.Fatalf("CheckpointOwnerRevision error=%v, want accepted=%t", err, row.want)
			}
			if row.want && (len(chain) != 2 || chain[0].Revision != 100 || chain[1].Previous != 100 || chain[1].Revision != 102 || len(chain[1].BatchMembers) != 2) {
				t.Fatalf("wrong acknowledged revision chain: %+v", chain)
			}
		})
	}
}

func evidenceBlock(fields string) []byte { return []byte("NATS/1.0\r\n" + fields + "\r\n") }

func evidenceRequest(subject, fields string, data []byte, wrote, read int, ack string) Exchange {
	var header []byte
	if fields != "" {
		header = evidenceBlock(fields)
	}
	return Exchange{Subject: subject, Connection: 1, ReplySubject: fmt.Sprintf("_INBOX.%d", wrote), Header: header, Data: data, Wrote: wrote, Replies: []Reply{{Read: read, Data: []byte(ack)}}}
}

func ownerPurgeConditions(previous uint64) string {
	return fmt.Sprintf("Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Expected-Last-Subject-Sequence: %d\r\nNats-Batch-Id: purge\r\nNats-Batch-Sequence: 2\r\nNats-Batch-Commit: 1\r\n", previous)
}

func ownerCheckpointConditions(revision uint64) string {
	return fmt.Sprintf("Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Expected-Last-Subject-Sequence: %d\r\nNats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.0\r\nNats-Batch-Id: checkpoint\r\nNats-Batch-Sequence: 1\r\nNats-Batch-Commit: 1\r\n", revision)
}

func ownerRevisionFixture() (AcquisitionEvidence, []Exchange, Exchange) {
	body := []byte(`{"term":2,"holder":"fanout-first","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
	active := evidenceRequest("$KV.envoy_fanout.owner.0", "Nats-Expected-Last-Subject-Sequence: 90\r\n", body, 10, 11, `{"stream":"KV_envoy_fanout","seq":100}`)
	first := evidenceRequest("$KV.envoy_fanout.markheld.ses_held", "Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Expected-Last-Subject-Sequence: 80\r\nNats-Batch-Id: purge\r\nNats-Batch-Sequence: 1\r\nKV-Operation: PURGE\r\n", nil, 12, 13, "")
	purge := evidenceRequest("$KV.envoy_fanout.owner.0", ownerPurgeConditions(100), body, 14, 15, `{"stream":"KV_envoy_fanout","seq":102,"batch":"purge","count":2}`)
	checkpoint := evidenceRequest("$KV.envoy_fanout.checkpoint.0", ownerCheckpointConditions(102), []byte("checkpoint"), 20, 21, `{"stream":"KV_envoy_fanout","seq":103,"batch":"checkpoint","count":1}`)
	acquisition := AcquisitionEvidence{Owner: listenerwire.FanoutOwner{Term: 2, Holder: "fanout-first", Phase: listenerwire.FanoutPhaseActive}, AcquiringRevision: 90, ActiveRevision: 100, Active: active}
	return acquisition, []Exchange{active, first, purge, checkpoint}, checkpoint
}

func TestSocketTraceRejectsReusedReplySubjectsWithoutMispairingConnections(t *testing.T) {
	t.Parallel()
	trace := &SocketTrace{conns: 2}
	trace.record(1, false, []byte("PUB first _INBOX.same 1\r\na\r\n"))
	trace.record(1, true, []byte("MSG _INBOX.same 1 2\r\n{}\r\n"))
	trace.record(1, false, []byte("PUB second _INBOX.same 1\r\nb\r\n"))
	trace.record(1, true, []byte("MSG _INBOX.same 1 2\r\n{}\r\n"))
	trace.record(2, false, []byte("PUB separate _INBOX.same 1\r\nc\r\n"))
	trace.record(2, true, []byte("MSG _INBOX.same 1 2\r\n{}\r\n"))
	exchanges := trace.Exchanges()
	if len(exchanges) != 3 {
		t.Fatalf("got %d exchanges, want three actual requests", len(exchanges))
	}
	for _, exchange := range exchanges[:2] {
		if _, err := PairedReply(exchange); err == nil {
			t.Fatalf("reused reply subject was accepted: %+v", exchange)
		}
	}
	if reply, err := PairedReply(exchanges[2]); err != nil || exchanges[2].Connection != 2 || string(reply.Data) != "{}" {
		t.Fatalf("distinct connection's causal reply was mispaired: %+v, %v", exchanges[2], err)
	}
}

func TestFirstAcquisitionRejectsMixedConnectionsAndUnrelatedConditions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*AcquisitionBaseline, []Exchange)
		want   bool
	}{
		{"causal acquisition", func(*AcquisitionBaseline, []Exchange) {}, true},
		{"opening other connection", func(_ *AcquisitionBaseline, e []Exchange) { e[0].Connection = 2 }, false},
		{"witness other connection", func(_ *AcquisitionBaseline, e []Exchange) { e[3].Connection = 2 }, false},
		{"active other connection", func(_ *AcquisitionBaseline, e []Exchange) { e[4].Connection = 2 }, false},
		{"reused witness reply subject", func(_ *AcquisitionBaseline, e []Exchange) { e[3].ReplySubject = e[2].ReplySubject }, false},
		{"opening transport status", func(_ *AcquisitionBaseline, e []Exchange) { e[0].Replies[0].Status = "NATS/1.0 503" }, false},
		{"active noncausal reply", func(_ *AcquisitionBaseline, e []Exchange) { e[4].Replies[0].Read = e[4].Wrote }, false},
		{"active condition names other subject", func(_ *AcquisitionBaseline, e []Exchange) {
			e[4].Header = evidenceBlock("Nats-Expected-Last-Subject-Sequence: 90\r\nNats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.1\r\n")
		}, false},
		{"active condition names other stream", func(_ *AcquisitionBaseline, e []Exchange) {
			e[4].Header = evidenceBlock("Nats-Expected-Last-Subject-Sequence: 90\r\nNats-Expected-Stream: OTHER\r\n")
		}, false},
		{"reordered publication input", func(_ *AcquisitionBaseline, e []Exchange) { e[len(e)-1].Wrote = 0 }, false},
		{"wrong checkpoint baseline stream", func(b *AcquisitionBaseline, _ []Exchange) { b.Checkpoint.Stream = "OTHER" }, false},
		{"wrong owner baseline stream", func(b *AcquisitionBaseline, _ []Exchange) { b.Owner.Stream = "OTHER" }, false},
		{"acquiring holder is stopped holder", func(_ *AcquisitionBaseline, e []Exchange) {
			e[1].Data = []byte(`{"term":2,"holder":"fanout-stopped","phase":"acquiring","copy_fence_seq":0,"mailbox_fence_seq":0}`)
			e[4].Data = []byte(`{"term":2,"holder":"fanout-stopped","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
		}, false},
		{"acquiring term does not increase", func(_ *AcquisitionBaseline, e []Exchange) {
			e[1].Data = []byte(`{"term":1,"holder":"fanout-first","phase":"acquiring","copy_fence_seq":0,"mailbox_fence_seq":0}`)
			e[4].Data = []byte(`{"term":1,"holder":"fanout-first","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
		}, false},
		{"first owner write already active", func(_ *AcquisitionBaseline, e []Exchange) {
			e[1].Data = []byte(`{"term":2,"holder":"fanout-first","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			baseline, exchanges := firstAcquisitionFixture()
			exchanges = append(exchanges, Exchange{Subject: "unrelated", Connection: 1, Wrote: 10})
			row.change(&baseline, exchanges)
			_, err := FirstAcquisition(exchanges, 0, baseline, 1, 11)
			if (err == nil) != row.want {
				t.Fatalf("FirstAcquisition error=%v, want accepted=%t", err, row.want)
			}
		})
	}
}

func TestFirstAcquisitionRejectsExtraPreactivationPublications(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		position   int
		connection int
		replyless  bool
	}{
		{"before acquiring", 25, 2, false},
		{"replyless before acquiring", 25, 2, true},
		{"between witnesses", 65, 1, false},
		{"replyless between witnesses", 65, 2, true},
		{"before active", 85, 1, false},
		{"replyless before active", 85, 2, true},
		{"at active position", 90, 1, false},
		{"replyless at active position", 90, 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			baseline, publications := firstAcquisitionFixture()
			for i := range publications {
				publications[i].Wrote *= 10
				publications[i].Replies[0].Read *= 10
			}
			if _, err := FirstAcquisition(publications, 0, baseline, 10, 110); err != nil {
				t.Fatalf("the exact two-witness census was refused: %v", err)
			}
			extra := evidenceRequest(baseline.Checkpoint.Subject, "", baseline.Checkpoint.Data, row.position, row.position+1, `{"stream":"KV_envoy_fanout","seq":89}`)
			extra.Connection = row.connection
			if row.replyless {
				extra.ReplySubject, extra.Replies = "", nil
			}
			at := len(publications)
			for i, publication := range publications {
				if publication.Wrote > row.position {
					at = i
					break
				}
			}
			publications = slices.Insert(publications, at, extra)
			if _, err := FirstAcquisition(publications, 0, baseline, 10, 110); err == nil {
				t.Fatal("an extra preactivation checkpoint publication was accepted")
			}
		})
	}
}

func firstAcquisitionFixture() (AcquisitionBaseline, []Exchange) {
	checkpoint := []byte(`{"source_stream_id":"source","source_seq":7,"mailbox_stream_id":"mailboxes"}`)
	stoppedOwner := []byte(`{"term":1,"holder":"fanout-stopped","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
	acquiringOwner := []byte(`{"term":2,"holder":"fanout-first","phase":"acquiring","copy_fence_seq":0,"mailbox_fence_seq":0}`)
	activeOwner := []byte(`{"term":2,"holder":"fanout-first","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
	baseline := AcquisitionBaseline{
		StreamID:   "state",
		Checkpoint: RawWrite{Stream: "KV_envoy_fanout", Subject: "$KV.envoy_fanout.checkpoint.0", StreamSequence: 80, Data: checkpoint},
		Owner:      RawWrite{Stream: "KV_envoy_fanout", Subject: "$KV.envoy_fanout.owner.0", StreamSequence: 79, Data: stoppedOwner},
	}
	openingReply := fmt.Sprintf(`{"message":{"subject":"$KV.envoy_fanout.checkpoint.0","seq":80,"data":%q}}`, base64.StdEncoding.EncodeToString(checkpoint))
	opening := evidenceRequest("$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "", []byte(`{"last_by_subj":"$KV.envoy_fanout.checkpoint.0"}`), 1, 2, openingReply)
	acquiring := evidenceRequest("$KV.envoy_fanout.owner.0", "Nats-Expected-Last-Subject-Sequence: 79\r\n", acquiringOwner, 3, 4, `{"stream":"KV_envoy_fanout","seq":90}`)
	common := "Nats-Expected-Stream: KV_envoy_fanout\r\nEnvoy-Checkpoint-Stream-Id: state\r\nEnvoy-Checkpoint-Stored-Seq: 80\r\nNats-Batch-Id: witness\r\n"
	first := evidenceRequest("$KV.envoy_fanout.checkpoint.0", common+"Nats-Batch-Sequence: 1\r\nNats-Expected-Last-Subject-Sequence: 80\r\n", checkpoint, 5, 6, "")
	second := evidenceRequest("$KV.envoy_fanout.checkpoint.0", common+"Nats-Batch-Sequence: 2\r\nNats-Expected-Last-Subject-Sequence: 90\r\nNats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.0\r\nNats-Batch-Commit: 1\r\n", checkpoint, 7, 8, `{"stream":"KV_envoy_fanout","seq":92,"batch":"witness","count":2}`)
	active := evidenceRequest("$KV.envoy_fanout.owner.0", "Nats-Expected-Last-Subject-Sequence: 90\r\n", activeOwner, 9, 10, `{"stream":"KV_envoy_fanout","seq":100}`)
	return baseline, []Exchange{opening, acquiring, first, second, active}
}

func TestDistinguishFirstWitnessesRequiresBothExactProvedMembers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*AcquisitionEvidence, *[]CheckpointOrigin)
		want   bool
	}{
		{"both exact members", func(*AcquisitionEvidence, *[]CheckpointOrigin) {}, true},
		{"missing first member", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) { *origins = (*origins)[1:] }, false},
		{"missing final member", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) { *origins = (*origins)[:1] }, false},
		{"duplicate member", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) { *origins = append(*origins, (*origins)[0]) }, false},
		{"changed body", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) {
			(*origins)[0].Request.Data = []byte("changed")
		}, false},
		{"other stream", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) { (*origins)[0].Stream = "OTHER" }, false},
		{"other sequence", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) { (*origins)[0].StreamSequence++ }, false},
		{"other connection", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) { (*origins)[0].Request.Connection++ }, false},
		{"later write", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) { (*origins)[0].Request.Wrote = 20 }, false},
		{"other batch", func(_ *AcquisitionEvidence, origins *[]CheckpointOrigin) {
			(*origins)[0].Request.Header = evidenceBlock("Nats-Batch-Id: other\r\n")
		}, false},
		{"unproved acquisition", func(a *AcquisitionEvidence, _ *[]CheckpointOrigin) { a.proved = false }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			baseline, publications := firstAcquisitionFixture()
			acquisition, err := FirstAcquisition(publications, 0, baseline, 1, 11)
			if err != nil {
				t.Fatal(err)
			}
			origins, err := CheckpointOrigins(publications, baseline.Checkpoint.Subject, 1, 11)
			if err != nil {
				t.Fatal(err)
			}
			later := CheckpointOrigin{Kind: "accepted-checkpoint", Stream: "KV_envoy_fanout", StreamSequence: 103, Request: evidenceRequest(baseline.Checkpoint.Subject, "", baseline.Checkpoint.Data, 12, 13, `{"stream":"KV_envoy_fanout","seq":103}`)}
			origins = append(origins, later)
			row.change(&acquisition, &origins)
			err = DistinguishFirstWitnesses(origins, acquisition)
			if (err == nil) != row.want {
				t.Fatalf("DistinguishFirstWitnesses error=%v, want accepted=%t", err, row.want)
			}
			if row.want && (origins[0].Kind != "first-acquisition-preactivation-witness" || origins[1].Kind != origins[0].Kind || origins[2].Kind != "accepted-checkpoint") {
				t.Fatalf("exact witness distinction changed another byte-identical ordinary origin: %+v", origins)
			}
			if !row.want {
				for _, origin := range origins {
					if origin.Kind == "first-acquisition-preactivation-witness" {
						t.Fatalf("partial or unproved batch received a distinction: %+v", origins)
					}
				}
			}
		})
	}
}

func TestCheckpointOriginsAccountsForReplylessMembers(t *testing.T) {
	t.Parallel()
	first := evidenceRequest("$KV.envoy_fanout.context.0.a", "Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Batch-Id: full\r\nNats-Batch-Sequence: 1\r\n", []byte("state"), 1, 2, "")
	inner := Exchange{Subject: "$KV.envoy_fanout.checkpoint.0", Connection: 1, Header: evidenceBlock("Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Batch-Id: full\r\nNats-Batch-Sequence: 2\r\n"), Data: []byte("checkpoint"), Wrote: 3}
	final := evidenceRequest("$KV.envoy_fanout.owner.0", "Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Batch-Id: full\r\nNats-Batch-Sequence: 3\r\nNats-Batch-Commit: 1\r\n", []byte("owner"), 4, 5, `{"stream":"KV_envoy_fanout","seq":103,"batch":"full","count":3}`)
	for _, row := range []struct {
		name   string
		change func(*[]Exchange)
		want   bool
	}{
		{"complete replyless checkpoint", func(*[]Exchange) {}, true},
		{"missing first member", func(p *[]Exchange) { *p = (*p)[1:] }, false},
		{"missing commit", func(p *[]Exchange) { *p = (*p)[:2] }, false},
		{"wrong connection", func(p *[]Exchange) { (*p)[1].Connection = 2 }, false},
		{"wrong member number", func(p *[]Exchange) {
			(*p)[1].Header = evidenceBlock("Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Batch-Id: full\r\nNats-Batch-Sequence: 4\r\n")
		}, false},
		{"extra replyless checkpoint", func(p *[]Exchange) { *p = append(*p, Exchange{Subject: inner.Subject, Connection: 2, Wrote: 6}) }, false},
		{"coalesced inner and final write", func(p *[]Exchange) { (*p)[2].Wrote = 3 }, true},
		{"reordered census", func(p *[]Exchange) { (*p)[0], (*p)[1] = (*p)[1], (*p)[0] }, false},
		{"acceptance beyond boundary", func(p *[]Exchange) {
			(*p)[2].Replies = []Reply{{Read: 8, Data: []byte(`{"stream":"KV_envoy_fanout","seq":103,"batch":"full","count":3}`)}}
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			publications := []Exchange{first, inner, final}
			row.change(&publications)
			origins, err := CheckpointOrigins(publications, inner.Subject, 0, 7)
			if (err == nil) != row.want {
				t.Fatalf("CheckpointOrigins error=%v, want accepted=%t", err, row.want)
			}
			if row.want && (len(origins) != 1 || origins[0].StreamSequence != 102 || origins[0].Request.ReplySubject != "" || string(origins[0].Request.Data) != "checkpoint") {
				t.Fatalf("replyless member lost exact batch identity or bytes: %+v", origins)
			}
		})
	}
}

func TestSocketTraceConnectionsRetainsActualClientNames(t *testing.T) {
	t.Parallel()
	trace := &SocketTrace{conns: 2, connections: []TraceConnection{{Connection: 1}, {Connection: 2}}}
	trace.record(1, false, []byte("CONNECT {\"na"))
	trace.record(1, false, []byte("me\":\"ordinary\"}\r\nPUB item 1\r\nx\r\n"))
	trace.record(2, false, []byte("CONNECT {\"name\":\"ordinary-pinned\"}\r\n"))
	connections := trace.Connections()
	if len(connections) != 2 || connections[0].Name != "ordinary" || connections[1].Name != "ordinary-pinned" {
		t.Fatalf("actual connection names were not retained: %+v", connections)
	}
}
