package fanouttest

import (
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
)

func laterAcquisitionFixture() ([]Exchange, time.Time) {
	baseline, publications := firstAcquisitionFixture()
	frontier := time.Unix(100, 0).UTC()
	checkpoint := []byte(`{"source_stream_id":"source","source_seq":7,"mailbox_stream_id":"mailboxes","ends_frontier_at":"1970-01-01T00:01:40Z"}`)
	publications[0].Replies[0].Data = []byte(fmt.Sprintf(`{"message":{"subject":%q,"seq":80,"data":%q}}`, baseline.Checkpoint.Subject, base64.StdEncoding.EncodeToString(checkpoint)))
	publications[2].Data, publications[3].Data = checkpoint, checkpoint
	ownerRead := evidenceRequest("$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "", []byte(`{"last_by_subj":"$KV.envoy_fanout.owner.0"}`), 1, 2,
		fmt.Sprintf(`{"message":{"subject":"$KV.envoy_fanout.owner.0","seq":79,"data":%q}}`, base64.StdEncoding.EncodeToString(baseline.Owner.Data)))
	publications = append([]Exchange{ownerRead}, publications...)
	publications[len(publications)-1].Wrote = 11
	publications[len(publications)-1].Replies[0].Read = 12
	state := retryStateRead(publications[4], 92, 9, 10, false)
	publications = append(publications[:5], state, publications[5])
	for i := range publications {
		publications[i].ReplySubject = fmt.Sprintf("_INBOX.later.%d", i)
		publications[i].WroteAt = time.Unix(110+int64(publications[i].Wrote), 0)
		for j := range publications[i].Replies {
			publications[i].Replies[j].ReadAt = time.Unix(110+int64(publications[i].Replies[j].Read), 0)
		}
	}
	return publications, frontier
}

func TestLaterAcquisitionRequiresActualOpeningOwnerAndAwaitedPhase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*[]Exchange, *int)
		want   bool
	}{
		{"actual later replica", func(*[]Exchange, *int) {}, true},
		{"owner read missing", func(p *[]Exchange, _ *int) { *p = (*p)[1:] }, false},
		{"owner read other connection", func(p *[]Exchange, _ *int) { (*p)[0].Connection = 2 }, false},
		{"owner read other revision", func(p *[]Exchange, _ *int) {
			owner := []byte(`{"term":1,"holder":"fanout-stopped","phase":"active","copy_fence_seq":1,"mailbox_fence_seq":2}`)
			(*p)[0].Replies[0].Data = []byte(fmt.Sprintf(`{"message":{"subject":"$KV.envoy_fanout.owner.0","seq":78,"data":%q}}`, base64.StdEncoding.EncodeToString(owner)))
		}, false},
		{"witness other connection", func(p *[]Exchange, _ *int) { (*p)[3].Connection = 2 }, false},
		{"wrong witness condition", func(p *[]Exchange, _ *int) {
			(*p)[4].Header = evidenceBlock("Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Batch-Id: witness\r\nNats-Batch-Sequence: 2\r\nNats-Batch-Commit: 1\r\n")
		}, false},
		{"wrong witness batch", func(p *[]Exchange, _ *int) {
			(*p)[4].Replies[0].Data = []byte(`{"stream":"KV_envoy_fanout","seq":92,"batch":"other","count":2}`)
		}, false},
		{"active ack misses awaited phase", func(_ *[]Exchange, mark *int) { *mark = 12 }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			publications, _ := laterAcquisitionFixture()
			mark := 13
			row.change(&publications, &mark)
			evidence, err := LaterAcquisition(publications, 0, "state", 0, mark)
			if (err == nil) != row.want {
				t.Fatalf("LaterAcquisition error=%v, want accepted=%t", err, row.want)
			}
			if row.want && (evidence.OwnerOpening == nil || len(evidence.WitnessAttempts) != 1 || evidence.WitnessAttempts[0].WitnessOrigins[0].Kind == "first-acquisition-preactivation-witness") {
				t.Fatalf("later acquisition lacks its actual opening or gained an exclusion: %+v", evidence)
			}
		})
	}
}

func TestAcceptedLaterCheckpointChecksFrontierWithoutRawDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		frontier time.Time
		want     bool
	}{
		{"same frontier", time.Unix(100, 0), true},
		{"absent frontier", time.Time{}, false},
		{"changed frontier", time.Unix(101, 0), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			publications, frontier := laterAcquisitionFixture()
			cp, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](publications[3].Data)
			if err != nil {
				t.Fatal(err)
			}
			cp.EndsFrontierAt = row.frontier
			body, err := listenerwire.EncodeFanout(cp)
			if err != nil {
				t.Fatal(err)
			}
			publications[3].Data, publications[4].Data = body, body
			publications[1].Replies[0].Data = []byte(fmt.Sprintf(`{"message":{"subject":"$KV.envoy_fanout.checkpoint.0","seq":80,"data":%q}}`, base64.StdEncoding.EncodeToString(body)))
			publications[5] = retryStateRead(publications[4], 92, 9, 10, false)
			acquisition, err := LaterAcquisition(publications, 0, "state", 0, 13)
			if err != nil {
				t.Fatal(err)
			}
			ordinary := evidenceRequest("$KV.envoy_fanout.checkpoint.0", ownerCheckpointConditions(100), body, 14, 15, `{"stream":"KV_envoy_fanout","seq":101,"batch":"checkpoint","count":1}`)
			ordinary.WroteAt, ordinary.Replies[0].ReadAt = time.Unix(124, 0), time.Unix(125, 0)
			publications = append(publications, ordinary)
			if _, err := CheckpointOwnerRevision(publications, 0, acquisition, ordinary); err != nil {
				t.Fatal(err)
			}
			origins, err := CheckpointOrigins(publications, "$KV.envoy_fanout.checkpoint.0", 0, 16)
			if err != nil {
				t.Fatal(err)
			}
			baseline, _ := firstAcquisitionFixture()
			census, err := ReconcileRawCheckpoints(nil, baseline, origins)
			if err != nil || len(census.Missing) != 3 || len(census.Observed) != 0 {
				t.Fatalf("raw gap disappeared: %+v, %v", census, err)
			}
			for _, origin := range origins {
				evidence, err := ClassifyCheckpointEvidence(origin, nil, nil, time.Unix(130, 0))
				if err != nil {
					t.Fatal(err)
				}
				err = CheckCheckpointFrontier(evidence, frontier, time.Unix(105, 0))
				if (err == nil) != row.want || evidence.Route != "accepted-request" || evidence.Interval != "protected" || evidence.Raw != nil {
					t.Fatalf("later member frontier error=%v evidence=%+v, want accepted=%t", err, evidence, row.want)
				}
			}
		})
	}
}

func TestCheckpointEvidenceRetainsExactCutoffUncertaintyAndPostCutoffRaw(t *testing.T) {
	t.Parallel()
	publications, frontier := laterAcquisitionFixture()
	ended := time.Unix(118, 0)
	origins, err := CheckpointOrigins(publications, "$KV.envoy_fanout.checkpoint.0", 0, 11)
	if err != nil {
		t.Fatal(err)
	}
	origin := origins[0]
	latePhase := &CheckpointPhaseBound{Mark: 11, At: time.Unix(121, 0), Phase: "after-ended-before-repair"}
	evidence, err := ClassifyCheckpointEvidence(origin, nil, latePhase, ended)
	if err != nil || evidence.Interval != "uncertain" || CheckCheckpointFrontier(evidence, frontier, time.Unix(105, 0)) != nil {
		t.Fatalf("late acknowledgement was treated as a post-cutoff write or an exemption: %+v, %v", evidence, err)
	}
	evidence.Checkpoint.EndsFrontierAt = time.Unix(101, 0)
	if err := CheckCheckpointFrontier(evidence, frontier, time.Unix(105, 0)); err == nil {
		t.Fatal("uncertain accepted content with a changed frontier was ignored")
	}
	evidence.Checkpoint.EndsFrontierAt = time.Time{}
	if err := CheckCheckpointFrontier(evidence, frontier, time.Unix(105, 0)); err == nil {
		t.Fatal("uncertain accepted content without its frontier was ignored")
	}
	origin.Acceptance.Replies = append([]Reply(nil), origin.Acceptance.Replies...)
	origin.Acceptance.Replies[0].ReadAt = time.Time{}
	earlyPhase := &CheckpointPhaseBound{Mark: 9, At: time.Unix(117, 0), Phase: "awaited-restart"}
	evidence, err = ClassifyCheckpointEvidence(origin, nil, earlyPhase, ended)
	if err != nil || evidence.Interval != "protected" {
		t.Fatalf("earlier causal phase not retained: %+v, %v", evidence, err)
	}
	header, err := WireHeaders(origin.Request.Header)
	if err != nil {
		t.Fatal(err)
	}
	raw := RawWrite{Stream: origin.Stream, Subject: origin.Request.Subject, StreamSequence: origin.StreamSequence, StoredAt: ended, Data: origin.Request.Data, Header: natsgo.Header{}}
	for name, value := range header {
		raw.Header.Set(name, value)
	}
	evidence, err = ClassifyCheckpointEvidence(origin, &raw, nil, ended)
	if err != nil || evidence.Interval != "post-cutoff" || evidence.Route != "raw-delivery" || !evidence.Raw.StoredAt.Equal(ended) {
		t.Fatalf("real exact-cutoff stored time was replaced or lost: %+v, %v", evidence, err)
	}
	post := origin
	post.Acceptance.WroteAt = ended
	post.Request.WroteAt = ended
	evidence, err = ClassifyCheckpointEvidence(post, nil, nil, ended)
	if err != nil || evidence.Interval != "post-cutoff" || evidence.Raw != nil {
		t.Fatalf("post-cutoff member request was not retained separately: %+v, %v", evidence, err)
	}
	lateFrontier := CheckpointFrontierEvidence{Route: "accepted-request", Interval: "protected", Checkpoint: listenerwire.FanoutCheckpoint{EndsFrontierAt: time.Unix(106, 0)}}
	if err := CheckCheckpointFrontier(lateFrontier, time.Time{}, time.Unix(105, 0)); err == nil {
		t.Fatal("the first active frontier was allowed after the retirement source")
	}
}

func TestCheckpointStraddlingBatchMemberRemainsChecked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		frontier time.Time
		want     bool
	}{
		{"same frontier", time.Unix(100, 0), true},
		{"absent frontier", time.Time{}, false},
		{"changed frontier", time.Unix(101, 0), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			publications, frontier := laterAcquisitionFixture()
			ended := time.Unix(116, 0)
			checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](publications[3].Data)
			if err != nil {
				t.Fatal(err)
			}
			checkpoint.EndsFrontierAt = row.frontier
			body, err := listenerwire.EncodeFanout(checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			publications[3].Data, publications[4].Data = body, body
			origins, err := CheckpointOrigins(publications, publications[3].Subject, 0, 11)
			if err != nil {
				t.Fatal(err)
			}
			baseline, _ := firstAcquisitionFixture()
			census, err := ReconcileRawCheckpoints(nil, baseline, origins)
			if err != nil || len(census.Missing) != 2 || len(census.Observed) != 0 {
				t.Fatalf("straddling member raw gap disappeared: %+v, %v", census, err)
			}
			member := origins[0]
			if !member.Request.WroteAt.Before(ended) || member.Acceptance.WroteAt.Before(ended) {
				t.Fatal("fixture does not straddle the exact ended cutoff")
			}
			evidence, err := ClassifyCheckpointEvidence(member, nil, nil, ended)
			if err != nil || evidence.Interval != "uncertain" || evidence.Route != "accepted-request" || evidence.Raw != nil {
				t.Fatalf("pre-cutoff member was excluded by its later commit: %+v, %v", evidence, err)
			}
			if err := CheckCheckpointFrontier(evidence, frontier, time.Unix(105, 0)); (err == nil) != row.want {
				t.Fatalf("straddling member frontier error=%v, want accepted=%t", err, row.want)
			}
		})
	}
}

func TestCheckpointPublicationCensusPreservesUnansweredAndLateReplies(t *testing.T) {
	t.Parallel()
	_, publications := firstAcquisitionFixture()
	late := evidenceRequest("$KV.envoy_fanout.checkpoint.0", "", []byte("late"), 12, 30, `{"stream":"KV_envoy_fanout","seq":101}`)
	unanswered := evidenceRequest(late.Subject, "", []byte("unanswered"), 14, 15, "")
	unanswered.Replies = nil
	publications = append(publications, late, unanswered)
	census, err := CensusCheckpointPublications(publications, late.Subject, 0, 20)
	if err != nil || len(census.Accepted) != 2 || len(census.Incomplete) != 2 || len(census.Incomplete[0].Request.Replies) != 1 || len(census.Incomplete[1].Request.Replies) != 0 {
		t.Fatalf("incomplete requests or late reply were dropped: %+v, %v", census, err)
	}
}
