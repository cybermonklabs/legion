package fanouttest

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func retryCheckpointRead(sequence uint64, header, body []byte, wrote, read int) Exchange {
	return evidenceRequest("$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "", []byte(`{"last_by_subj":"$KV.envoy_fanout.checkpoint.0"}`), wrote, read,
		fmt.Sprintf(`{"message":{"subject":"$KV.envoy_fanout.checkpoint.0","seq":%d,"hdrs":%q,"data":%q}}`, sequence, base64.StdEncoding.EncodeToString(header), base64.StdEncoding.EncodeToString(body)))
}

func retryWitnessConditions(batch string, member int, checkpoint uint64) string {
	common := fmt.Sprintf("Nats-Expected-Stream: KV_envoy_fanout\r\nEnvoy-Checkpoint-Stream-Id: state\r\nEnvoy-Checkpoint-Stored-Seq: 39\r\nNats-Batch-Id: %s\r\nNats-Batch-Sequence: %d\r\n", batch, member)
	if member == 1 {
		return common + fmt.Sprintf("Nats-Expected-Last-Subject-Sequence: %d\r\n", checkpoint)
	}
	return common + "Nats-Expected-Last-Subject-Sequence: 44\r\nNats-Expected-Last-Subject-Sequence-Subject: $KV.envoy_fanout.owner.0\r\nNats-Batch-Commit: 1\r\n"
}

func retryStateRead(commit Exchange, sequence uint64, wrote, read int, undecided bool) Exchange {
	chunk := evidenceRequest("$JS.API.DIRECT.GET.KV_envoy_fanout", "", []byte(fmt.Sprintf(`{"multi_last":["$KV.envoy_fanout.checkpoint.0","$KV.envoy_fanout.authority.0.INFRA"],"up_to_seq":%d,"max_bytes":67108864}`, sequence)), wrote, read, "")
	if undecided {
		chunk.Replies[0].Status = "NATS/1.0 404 No Results"
		chunk.Replies[0].Header = []byte("NATS/1.0 404 No Results\r\n\r\n")
		return chunk
	}
	chunk.Replies = []Reply{
		{Status: "NATS/1.0", Header: evidenceBlock("Nats-Stream: KV_envoy_fanout\r\nNats-Subject: $KV.envoy_fanout.authority.0.INFRA\r\nNats-Sequence: 38\r\nNats-Time-Stamp: 1970-01-01T00:01:40Z\r\nNats-Num-Pending: 1\r\n"), Data: []byte(`{"project":"INFRA","keys":[]}`), Read: read},
		{Status: "NATS/1.0", Header: []byte(strings.TrimSuffix(string(commit.Header), "\r\n") + fmt.Sprintf("Nats-Stream: KV_envoy_fanout\r\nNats-Subject: $KV.envoy_fanout.checkpoint.0\r\nNats-Sequence: %d\r\nNats-Time-Stamp: 1970-01-01T00:01:40Z\r\nNats-Num-Pending: 0\r\n\r\n", sequence)), Data: commit.Data, Read: read},
		{Status: "NATS/1.0 204 EOB", Header: []byte(fmt.Sprintf("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-Last-Sequence: %d\r\nNats-UpTo-Sequence: %d\r\n\r\n", sequence, sequence)), Read: read},
	}
	return chunk
}

func laterRetryAcquisitionFixture() []Exchange {
	body := []byte(`{"source_stream_id":"source","source_seq":72,"mailbox_stream_id":"mailboxes","ends_frontier_at":"1970-01-01T00:01:40Z"}`)
	opening := retryCheckpointRead(42, evidenceBlock("Envoy-Checkpoint-Stored-Seq: 39\r\nEnvoy-Checkpoint-Stream-Id: state\r\n"), body, 132, 137)
	owner := evidenceRequest("$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "", []byte(`{"last_by_subj":"$KV.envoy_fanout.owner.0"}`), 138, 140,
		fmt.Sprintf(`{"message":{"subject":"$KV.envoy_fanout.owner.0","seq":43,"data":%q}}`, base64.StdEncoding.EncodeToString([]byte(`{"term":3,"holder":"fanout-3","phase":"active","copy_fence_seq":73,"mailbox_fence_seq":7}`))))
	acquiring := evidenceRequest("$KV.envoy_fanout.owner.0", "Nats-Expected-Last-Subject-Sequence: 43\r\n", []byte(`{"term":4,"holder":"fanout-4","phase":"acquiring","copy_fence_seq":0,"mailbox_fence_seq":0}`), 141, 142, `{"stream":"KV_envoy_fanout","seq":44}`)
	first := evidenceRequest("$KV.envoy_fanout.checkpoint.0", retryWitnessConditions("first", 1, 42), body, 143, 144, "")
	firstCommit := evidenceRequest(first.Subject, retryWitnessConditions("first", 2, 42), body, 145, 146, `{"stream":"KV_envoy_fanout","seq":46,"batch":"first","count":2}`)
	undecided := retryStateRead(firstCommit, 46, 149, 151, true)
	reread := retryCheckpointRead(46, firstCommit.Header, body, 172, 173)
	second := evidenceRequest(first.Subject, retryWitnessConditions("second", 1, 46), body, 175, 176, "")
	secondCommit := evidenceRequest(first.Subject, retryWitnessConditions("second", 2, 46), body, 177, 188, `{"stream":"KV_envoy_fanout","seq":48,"batch":"second","count":2}`)
	complete := retryStateRead(secondCommit, 48, 191, 192, false)
	active := evidenceRequest(acquiring.Subject, "Nats-Expected-Last-Subject-Sequence: 44\r\n", []byte(`{"term":4,"holder":"fanout-4","phase":"active","copy_fence_seq":75,"mailbox_fence_seq":8}`), 194, 195, `{"stream":"KV_envoy_fanout","seq":49}`)
	publications := []Exchange{opening, owner, acquiring, first, firstCommit, undecided, reread, second, secondCommit, complete, active}
	for i := range publications {
		publications[i].WroteAt = time.Unix(int64(publications[i].Wrote), 0)
		for j := range publications[i].Replies {
			publications[i].Replies[j].ReadAt = time.Unix(int64(publications[i].Replies[j].Read), 0)
		}
	}
	return publications
}

func TestLaterAcquisitionProvesEveryAcceptedRetryPair(t *testing.T) {
	t.Parallel()
	publications := laterRetryAcquisitionFixture()
	acquisition, err := LaterAcquisition(publications, 0, "state", 0, 196)
	if err != nil {
		t.Fatal(err)
	}
	if acquisition.proved || acquisition.StoredSequence != 39 || acquisition.AcquiringRevision != 44 || acquisition.ActiveRevision != 49 || len(acquisition.WitnessAttempts) != 2 {
		t.Fatalf("retry acquisition lost provenance or gained a first-acquisition distinction: %+v", acquisition)
	}
	for i, want := range []struct {
		read, first, commit, state int
		sequence                   uint64
	}{{132, 143, 145, 149, 46}, {172, 175, 177, 191, 48}} {
		attempt := acquisition.WitnessAttempts[i]
		if attempt.CheckpointRead.Wrote != want.read || attempt.Witnesses[0].Wrote != want.first || attempt.Witnesses[1].Wrote != want.commit || attempt.WitnessSequence != want.sequence || len(attempt.StateReads) != 1 || attempt.StateReads[0].Wrote != want.state {
			t.Fatalf("accepted retry attempt %d lost its causal exchanges: %+v", i, attempt)
		}
		for member, origin := range attempt.WitnessOrigins {
			if origin.StreamSequence != want.sequence-1+uint64(member) || origin.Kind != "accepted-checkpoint-batch-member" || !bytes.Equal(origin.Request.Data, publications[3].Data) {
				t.Fatalf("accepted attempt %d member %d lost its ordinary checkpoint origin: %+v", i, member, origin)
			}
		}
	}
	origins, err := CheckpointOrigins(publications, "$KV.envoy_fanout.checkpoint.0", 0, 196)
	if err != nil || len(origins) != 4 {
		t.Fatalf("complete checkpoint census: %+v, %v", origins, err)
	}
	if err := MatchAcquisitionWitnesses(origins, acquisition); err != nil {
		t.Fatal(err)
	}
	baseline := AcquisitionBaseline{Checkpoint: RawWrite{Stream: "KV_envoy_fanout", Subject: "$KV.envoy_fanout.checkpoint.0", StreamSequence: 42}}
	census, err := ReconcileRawCheckpoints(nil, baseline, origins)
	if err != nil || len(census.Missing) != 4 || len(census.Observed) != 0 {
		t.Fatalf("accepted retry attempts lost their explicit raw-delivery gaps: %+v, %v", census, err)
	}
	if err := DistinguishFirstWitnesses(origins, acquisition); err == nil {
		t.Fatal("later retries received a first-acquisition distinction")
	}
	for _, origin := range origins {
		evidence, err := ClassifyCheckpointEvidence(origin, nil, nil, time.Unix(200, 0))
		if err != nil || evidence.Raw != nil || evidence.Interval != "protected" || evidence.Route != "accepted-request" {
			t.Fatalf("later witness lost protected content or fabricated a raw delivery: %+v, %v", evidence, err)
		}
		if err := CheckCheckpointFrontier(evidence, time.Unix(100, 0), time.Unix(105, 0)); err != nil {
			t.Fatal(err)
		}
		evidence.Checkpoint.EndsFrontierAt = time.Time{}
		if err := CheckCheckpointFrontier(evidence, time.Unix(100, 0), time.Unix(105, 0)); err == nil {
			t.Fatal("a later retry member escaped the frontier assertion")
		}
	}
	checkpoint := evidenceRequest("$KV.envoy_fanout.checkpoint.0", ownerCheckpointConditions(49), publications[3].Data, 198, 199, `{"stream":"KV_envoy_fanout","seq":50,"batch":"checkpoint","count":1}`)
	if chain, err := CheckpointOwnerRevision(append(publications, checkpoint), 0, acquisition, checkpoint); err != nil || len(chain) != 1 || chain[0].Revision != 49 {
		t.Fatalf("post-retry active owner chain: %+v, %v", chain, err)
	}
}

func TestLaterAcquisitionProvesThreeAcceptedAttempts(t *testing.T) {
	t.Parallel()
	p := laterRetryAcquisitionFixture()
	p[9] = retryStateRead(p[8], 48, 191, 192, true)
	reread := retryCheckpointRead(48, p[8].Header, p[3].Data, 193, 194)
	first := evidenceRequest(p[3].Subject, retryWitnessConditions("third", 1, 48), p[3].Data, 195, 196, "")
	commit := evidenceRequest(p[3].Subject, retryWitnessConditions("third", 2, 48), p[3].Data, 197, 198, `{"stream":"KV_envoy_fanout","seq":50,"batch":"third","count":2}`)
	complete := retryStateRead(commit, 50, 199, 200, false)
	p[10].Wrote, p[10].WroteAt = 201, time.Unix(201, 0)
	p[10].Replies[0] = Reply{Read: 202, ReadAt: time.Unix(202, 0), Data: []byte(`{"stream":"KV_envoy_fanout","seq":51}`)}
	p = slices.Insert(p, 10, reread, first, commit, complete)
	acquisition, err := LaterAcquisition(p, 0, "state", 0, 203)
	if err != nil || len(acquisition.WitnessAttempts) != 3 {
		t.Fatalf("three causally explained accepted attempts were not retained: %+v, %v", acquisition, err)
	}
	origins, err := CheckpointOrigins(p, p[3].Subject, 0, 203)
	if err != nil || len(origins) != 6 {
		t.Fatalf("three-attempt publication census: %+v, %v", origins, err)
	}
	if err := MatchAcquisitionWitnesses(origins, acquisition); err != nil {
		t.Fatal(err)
	}
}

func TestLaterAcquisitionRetainsAcceptedPairsWhenStateProofFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		response int
		attempts int
	}{
		{"first_state_response_missing", 5, 1},
		{"final_state_response_missing", 9, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			publications := laterRetryAcquisitionFixture()
			publications[row.response].Replies = nil
			evidence, err := LaterAcquisition(publications, 0, "state", 0, 196)
			if err == nil || evidence.correlated || len(evidence.WitnessAttempts) != row.attempts {
				t.Fatalf("unproved state answer discarded already accepted pairs: %+v, %v", evidence, err)
			}
		})
	}
}

func TestLaterAcquisitionRejectsUnprovedRetryChains(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func([]Exchange) []Exchange
	}{
		{"missing_reread", func(p []Exchange) []Exchange { return slices.Delete(p, 6, 7) }},
		{"reread_before_undecided_response", func(p []Exchange) []Exchange { p[5].Replies[0].Read = 174; return p }},
		{"reread_reply_after_witness", func(p []Exchange) []Exchange { p[6].Replies[0].Read = 176; return p }},
		{"missing_undecided_request", func(p []Exchange) []Exchange { return slices.Delete(p, 5, 6) }},
		{"missing_undecided_response", func(p []Exchange) []Exchange { p[5].Replies = nil; return p }},
		{"undecided_before_commit_answer", func(p []Exchange) []Exchange { p[4].Replies[0].Read = 150; return p }},
		{"successful_response_does_not_justify_retry", func(p []Exchange) []Exchange { p[5] = retryStateRead(p[4], 46, 149, 151, false); return p }},
		{"missing_final_state_request", func(p []Exchange) []Exchange { return slices.Delete(p, 9, 10) }},
		{"missing_final_state_response", func(p []Exchange) []Exchange { p[9].Replies = nil; return p }},
		{"final_state_response_after_active", func(p []Exchange) []Exchange { p[9].Replies[2].Read = 195; return p }},
		{"final_state_not_complete", func(p []Exchange) []Exchange { p[9].Replies = slices.Delete(p[9].Replies, 0, 1); return p }},
		{"final_state_missing_terminator", func(p []Exchange) []Exchange { p[9].Replies = p[9].Replies[:2]; return p }},
		{"final_state_still_undecided", func(p []Exchange) []Exchange { p[9] = retryStateRead(p[8], 48, 191, 192, true); return p }},
		{"wrong_reread_checkpoint", func(p []Exchange) []Exchange {
			p[6] = retryCheckpointRead(42, p[4].Header, p[3].Data, 172, 173)
			return p
		}},
		{"wrong_reread_identity", func(p []Exchange) []Exchange {
			p[6] = retryCheckpointRead(46, bytes.ReplaceAll(p[4].Header, []byte("Id: state"), []byte("Id: other")), p[3].Data, 172, 173)
			return p
		}},
		{"wrong_reread_stored_sequence", func(p []Exchange) []Exchange {
			p[6] = retryCheckpointRead(46, bytes.ReplaceAll(p[4].Header, []byte("Seq: 39"), []byte("Seq: 46")), p[3].Data, 172, 173)
			return p
		}},
		{"changed_reread_bytes", func(p []Exchange) []Exchange {
			p[6] = retryCheckpointRead(46, p[4].Header, []byte("changed"), 172, 173)
			return p
		}},
		{"wrong_checkpoint_condition", func(p []Exchange) []Exchange {
			p[7].Header = evidenceBlock(retryWitnessConditions("second", 1, 42))
			return p
		}},
		{"wrong_owner_revision", func(p []Exchange) []Exchange {
			p[8].Header = bytes.ReplaceAll(p[8].Header, []byte("Sequence: 44"), []byte("Sequence: 43"))
			return p
		}},
		{"wrong_owner_subject", func(p []Exchange) []Exchange {
			p[8].Header = bytes.ReplaceAll(p[8].Header, []byte("owner.0"), []byte("owner.1"))
			return p
		}},
		{"wrong_witness_identity", func(p []Exchange) []Exchange {
			p[7].Header = bytes.ReplaceAll(p[7].Header, []byte("Id: state"), []byte("Id: other"))
			return p
		}},
		{"changed_witness_bytes", func(p []Exchange) []Exchange { p[7].Data = append(bytes.Clone(p[7].Data), ' '); return p }},
		{"mixed_witness_connection", func(p []Exchange) []Exchange { p[7].Connection = 2; return p }},
		{"mixed_reread_connection", func(p []Exchange) []Exchange { p[6].Connection = 2; return p }},
		{"mixed_state_connection", func(p []Exchange) []Exchange { p[5].Connection = 2; return p }},
		{"reused_witness_reply", func(p []Exchange) []Exchange { p[7].ReplySubject = p[3].ReplySubject; return p }},
		{"reused_state_reply", func(p []Exchange) []Exchange { p[9].ReplySubject = p[5].ReplySubject; return p }},
		{"reused_owner_opening_reply", func(p []Exchange) []Exchange { p[6].ReplySubject = p[1].ReplySubject; return p }},
		{"missing_first_commit_answer", func(p []Exchange) []Exchange { p[4].Replies = nil; return p }},
		{"missing_second_commit_answer", func(p []Exchange) []Exchange { p[8].Replies = nil; return p }},
		{"ambiguous_commit_answer", func(p []Exchange) []Exchange { p[8].Replies = append(p[8].Replies, p[8].Replies[0]); return p }},
		{"wrong_commit_stream", func(p []Exchange) []Exchange {
			p[8].Replies[0].Data = []byte(`{"stream":"OTHER","seq":48,"batch":"second","count":2}`)
			return p
		}},
		{"reused_batch", func(p []Exchange) []Exchange {
			p[7].Header = bytes.ReplaceAll(p[7].Header, []byte("second"), []byte("first"))
			p[8].Header = bytes.ReplaceAll(p[8].Header, []byte("second"), []byte("first"))
			return p
		}},
		{"wrong_state_bound", func(p []Exchange) []Exchange {
			p[5].Data = bytes.ReplaceAll(p[5].Data, []byte(`"up_to_seq":46`), []byte(`"up_to_seq":42`))
			return p
		}},
		{"wrong_final_state_identity", func(p []Exchange) []Exchange {
			p[9].Replies[1].Header = bytes.ReplaceAll(p[9].Replies[1].Header, []byte("Id: state"), []byte("Id: other"))
			return p
		}},
		{"changed_final_state_checkpoint", func(p []Exchange) []Exchange { p[9].Replies[1].Data = []byte("changed"); return p }},
		{"unexplained_extra_checkpoint", func(p []Exchange) []Exchange {
			return slices.Insert(p, 10, evidenceRequest(p[3].Subject, "", p[3].Data, 193, 194, `{"stream":"KV_envoy_fanout","seq":49}`))
		}},
		{"replyless_extra_checkpoint", func(p []Exchange) []Exchange {
			return slices.Insert(p, 10, Exchange{Subject: p[3].Subject, Connection: 2, Wrote: 193})
		}},
		{"extra_checkpoint_before_acquiring", func(p []Exchange) []Exchange {
			return slices.Insert(p, 2, Exchange{Subject: p[3].Subject, Connection: 1, Wrote: 140})
		}},
		{"reordered_publications", func(p []Exchange) []Exchange { p[6], p[7] = p[7], p[6]; return p }},
		{"missing_first_member", func(p []Exchange) []Exchange { return slices.Delete(p, 3, 4) }},
		{"missing_second_pair_member", func(p []Exchange) []Exchange { return slices.Delete(p, 7, 8) }},
		{"duplicate_reread", func(p []Exchange) []Exchange { return slices.Insert(p, 7, p[6]) }},
		{"reread_wrong_subject", func(p []Exchange) []Exchange {
			p[6].Data = []byte(`{"last_by_subj":"$KV.envoy_fanout.checkpoint.1"}`)
			return p
		}},
		{"ambiguous_reread", func(p []Exchange) []Exchange { p[6].Ambiguous = true; return p }},
		{"ambiguous_state_response", func(p []Exchange) []Exchange { p[9].Ambiguous = true; return p }},
		{"reordered_state_responses", func(p []Exchange) []Exchange { p[9].Replies[0].Read = 193; return p }},
		{"wrong_final_state_sequence", func(p []Exchange) []Exchange {
			p[9].Replies[1].Header = bytes.ReplaceAll(p[9].Replies[1].Header, []byte("Nats-Sequence: 48"), []byte("Nats-Sequence: 46"))
			return p
		}},
		{"wrong_final_state_stream", func(p []Exchange) []Exchange {
			p[9].Replies[1].Header = bytes.ReplaceAll(p[9].Replies[1].Header, []byte("Nats-Stream: KV_envoy_fanout"), []byte("Nats-Stream: OTHER"))
			return p
		}},
		{"wrong_terminator_bound", func(p []Exchange) []Exchange {
			p[9].Replies[2].Header = bytes.ReplaceAll(p[9].Replies[2].Header, []byte("Nats-UpTo-Sequence: 48"), []byte("Nats-UpTo-Sequence: 46"))
			return p
		}},
		{"duplicate_state_subject", func(p []Exchange) []Exchange {
			p[9].Data = bytes.ReplaceAll(p[9].Data, []byte("$KV.envoy_fanout.authority.0.INFRA"), []byte("$KV.envoy_fanout.checkpoint.0"))
			return p
		}},
		{"extra_state_read_before_witness", func(p []Exchange) []Exchange { return slices.Insert(p, 2, retryStateRead(p[4], 46, 140, 141, true)) }},
		{"first_attempt_wrong_owner_revision", func(p []Exchange) []Exchange {
			p[4].Header = bytes.ReplaceAll(p[4].Header, []byte("Sequence: 44"), []byte("Sequence: 43"))
			return p
		}},
		{"first_attempt_wrong_identity", func(p []Exchange) []Exchange {
			p[3].Header = bytes.ReplaceAll(p[3].Header, []byte("Id: state"), []byte("Id: other"))
			return p
		}},
		{"changed_first_attempt_bytes", func(p []Exchange) []Exchange { p[3].Data = []byte("changed"); return p }},
		{"ambiguous_first_commit_answer", func(p []Exchange) []Exchange { p[4].Ambiguous = true; return p }},
		{"state_read_after_reread", func(p []Exchange) []Exchange { p[5].Wrote = 174; return p }},
		{"missing_first_member_reply", func(p []Exchange) []Exchange { p[3].Replies = nil; return p }},
		{"extra_batch_member", func(p []Exchange) []Exchange {
			extra := evidenceRequest("$KV.envoy_fanout.context.0.extra", "Nats-Expected-Stream: KV_envoy_fanout\r\nNats-Batch-Id: first\r\nNats-Batch-Sequence: 3\r\n", nil, 147, 148, "")
			return slices.Insert(p, 5, extra)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := LaterAcquisition(row.change(laterRetryAcquisitionFixture()), 0, "state", 0, 196); err == nil {
				t.Fatal("unproved retry chain was accepted")
			}
		})
	}
}

func TestMatchAcquisitionWitnessesRequiresEveryRetryOriginOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func([]CheckpointOrigin) []CheckpointOrigin
	}{
		{"missing_first_attempt", func(o []CheckpointOrigin) []CheckpointOrigin { return o[2:] }},
		{"missing_second_attempt", func(o []CheckpointOrigin) []CheckpointOrigin { return o[:2] }},
		{"missing_inner_member", func(o []CheckpointOrigin) []CheckpointOrigin { return slices.Delete(o, 2, 3) }},
		{"duplicate_member", func(o []CheckpointOrigin) []CheckpointOrigin { return append(o, o[2]) }},
		{"changed_acceptance", func(o []CheckpointOrigin) []CheckpointOrigin { o[2].Acceptance.ReplySubject = "other"; return o }},
		{"changed_batch_members", func(o []CheckpointOrigin) []CheckpointOrigin { o[2].BatchMembers = o[2].BatchMembers[:1]; return o }},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := laterRetryAcquisitionFixture()
			acquisition, err := LaterAcquisition(p, 0, "state", 0, 196)
			if err != nil {
				t.Fatal(err)
			}
			origins, err := CheckpointOrigins(p, "$KV.envoy_fanout.checkpoint.0", 0, 196)
			if err != nil {
				t.Fatal(err)
			}
			if err := MatchAcquisitionWitnesses(row.change(origins), acquisition); err == nil {
				t.Fatal("incomplete or ambiguous retry origin census was accepted")
			}
		})
	}
}

func TestFirstAcquisitionRejectsAcceptedRetryChain(t *testing.T) {
	t.Parallel()
	p := laterRetryAcquisitionFixture()
	baseline := AcquisitionBaseline{StreamID: "state", Checkpoint: RawWrite{Stream: "KV_envoy_fanout", Subject: "$KV.envoy_fanout.checkpoint.0", StreamSequence: 42, Data: p[3].Data}, Owner: RawWrite{Stream: "KV_envoy_fanout", Subject: "$KV.envoy_fanout.owner.0", StreamSequence: 43}}
	baseline.Checkpoint.Header = map[string][]string{"Envoy-Checkpoint-Stored-Seq": {"39"}, "Envoy-Checkpoint-Stream-Id": {"state"}}
	owner, err := acquisitionRead(p[1], baseline.Owner.Subject)
	if err != nil {
		t.Fatal(err)
	}
	baseline.Owner.Data = owner.Data
	single := slices.Delete(slices.Clone(p), 5, 9)
	single[5] = retryStateRead(single[4], 46, 191, 192, false)
	if evidence, err := FirstAcquisition(single, 0, baseline, 0, 196); err != nil || len(evidence.WitnessAttempts) != 1 {
		t.Fatalf("the exact original first pair was refused: %+v, %v", evidence, err)
	}
	if _, err := FirstAcquisition(p, 0, baseline, 0, 196); err == nil {
		t.Fatal("first acquisition accepted more than its exact original pair")
	}
}
