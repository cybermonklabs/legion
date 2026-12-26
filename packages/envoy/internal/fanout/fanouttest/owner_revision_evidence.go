package fanouttest

import (
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// OwnerRevisionEvidence is an acknowledged owner-key revision, rooted in the first activation.
// BatchMembers retains the complete purge batch when its owner-key member advances the revision.
type OwnerRevisionEvidence struct {
	Previous     uint64     `json:"previous_revision"`
	Revision     uint64     `json:"revision"`
	Write        Exchange   `json:"write"`
	BatchMembers []Exchange `json:"batch_members,omitempty"`
}

// CheckpointOwnerRevision proves the exact owner revision each checkpoint conditions on from the
// first active write and every intervening acknowledged same-term owner-key write.
func CheckpointOwnerRevision(publications []Exchange, partition uint32, acquisition AcquisitionEvidence, checkpoint Exchange) ([]OwnerRevisionEvidence, error) {
	stream := "KV_" + native.FanoutBucket
	ownerSubject := "$KV." + native.FanoutBucket + "." + store.OwnerKey(partition)
	checkpointSubject := "$KV." + native.FanoutBucket + "." + listenerwire.CheckpointKey(partition)
	activeAck, err := AcceptedAck(acquisition.Active)
	if err != nil || acquisition.Active.Subject != ownerSubject || activeAck.Stream != stream || activeAck.Sequence != acquisition.ActiveRevision {
		return nil, fmt.Errorf("unproved active owner root: %+v, %v", activeAck, err)
	}
	active, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](acquisition.Active.Data)
	if err != nil || active.Term != acquisition.Owner.Term || active.Holder != acquisition.Owner.Holder || active.Phase != listenerwire.FanoutPhaseActive {
		return nil, fmt.Errorf("active root does not name the acquisition: %+v, %v", active, err)
	}
	activeHeader, err := WireHeaders(acquisition.Active.Header)
	if err != nil || activeHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(acquisition.AcquiringRevision, 10) ||
		activeHeader["nats-expected-last-subject-sequence-subject"] != "" || activeHeader["nats-expected-stream"] != "" && activeHeader["nats-expected-stream"] != stream {
		return nil, fmt.Errorf("active owner root has an unrelated acquisition condition: %q, %v", acquisition.Active.Header, err)
	}
	if checkpoint.Connection != acquisition.Active.Connection || checkpoint.Subject != checkpointSubject || checkpoint.Wrote <= acquisition.Active.Replies[0].Read {
		return nil, fmt.Errorf("checkpoint is not on the acquisition's actual connection after activation: %+v", checkpoint)
	}
	chain := []OwnerRevisionEvidence{{Previous: acquisition.AcquiringRevision, Revision: acquisition.ActiveRevision, Write: acquisition.Active}}
	seenCheckpoint := false
	previousPosition := -1
	for _, publication := range publications {
		if publication.Wrote < previousPosition {
			return nil, fmt.Errorf("captured publications are reordered at position %d after %d", publication.Wrote, previousPosition)
		}
		previousPosition = publication.Wrote
		if publication.Wrote == checkpoint.Wrote && publication.Connection == checkpoint.Connection && publication.Subject == checkpoint.Subject {
			seenCheckpoint = true
		}
	}
	if !seenCheckpoint {
		return nil, fmt.Errorf("checkpoint is absent from the captured publication sequence")
	}
	revision, lastRead, lastWrite := activeAck.Sequence, acquisition.Active.Replies[0].Read, acquisition.Active.Wrote
	for _, publication := range publications {
		if publication.Subject != ownerSubject || publication.Wrote <= acquisition.Active.Wrote || publication.Wrote >= checkpoint.Wrote {
			continue
		}
		if publication.Connection != acquisition.Active.Connection || publication.Wrote <= lastWrite || publication.Wrote <= lastRead {
			return nil, fmt.Errorf("owner revision link has unknown connection or request order: %+v", publication)
		}
		record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](publication.Data)
		if err != nil || record.Term != active.Term || record.Holder != active.Holder || record.Phase != listenerwire.FanoutPhaseActive {
			return nil, fmt.Errorf("owner revision link changes acquisition: %+v, %v", record, err)
		}
		header, err := WireHeaders(publication.Header)
		if err != nil {
			return nil, err
		}
		if header["nats-expected-last-subject-sequence"] != strconv.FormatUint(revision, 10) || header["nats-expected-last-subject-sequence-subject"] != "" ||
			header["nats-expected-stream"] != "" && header["nats-expected-stream"] != stream {
			return nil, fmt.Errorf("owner revision link does not condition its exact owner subject on previous revision %d: %q", revision, publication.Header)
		}
		ack, err := AcceptedAck(publication)
		if err != nil || ack.Stream != stream || ack.Sequence <= revision || publication.Replies[0].Read >= checkpoint.Wrote {
			return nil, fmt.Errorf("owner revision link lacks a causal state-stream acceptance before checkpoint: %+v, %v", ack, err)
		}
		link := OwnerRevisionEvidence{Previous: revision, Revision: ack.Sequence, Write: publication}
		if batch := header["nats-batch-id"]; batch != "" {
			link.BatchMembers, err = acceptedOwnerBatch(publications, publication, revision, lastRead, stream, ownerSubject)
			if err != nil {
				return nil, err
			}
		}
		chain = append(chain, link)
		revision, lastRead, lastWrite = ack.Sequence, publication.Replies[0].Read, publication.Wrote
	}
	header, err := WireHeaders(checkpoint.Header)
	if err != nil {
		return nil, err
	}
	if header["nats-expected-stream"] != stream || header["nats-expected-last-subject-sequence-subject"] != ownerSubject || header["nats-expected-last-subject-sequence"] != strconv.FormatUint(revision, 10) {
		return nil, fmt.Errorf("checkpoint does not condition on latest proven owner revision %d of %s in %s: %q", revision, ownerSubject, stream, checkpoint.Header)
	}
	ack, err := AcceptedAck(checkpoint)
	if err != nil || ack.Stream != stream || ack.Sequence <= revision {
		return nil, fmt.Errorf("checkpoint has no matching causal state-stream acceptance: %+v, %v", ack, err)
	}
	return chain, nil
}

func acceptedOwnerBatch(publications []Exchange, commit Exchange, previous uint64, previousRead int, stream, ownerSubject string) ([]Exchange, error) {
	header, err := WireHeaders(commit.Header)
	if err != nil {
		return nil, err
	}
	batch := header["nats-batch-id"]
	var members []Exchange
	for _, publication := range publications {
		fields, err := WireHeaders(publication.Header)
		if err != nil {
			return nil, err
		}
		if fields["nats-batch-id"] != batch {
			continue
		}
		if publication.Connection != commit.Connection || fields["nats-expected-stream"] != stream || fields["nats-batch-sequence"] != strconv.Itoa(len(members)+1) {
			return nil, fmt.Errorf("owner revision batch %s has a wrong connection, stream or member order", batch)
		}
		if len(members) > 0 && publication.Wrote <= members[len(members)-1].Wrote {
			return nil, fmt.Errorf("owner revision batch %s has reordered writes", batch)
		}
		if fields["nats-expected-last-subject-sequence-subject"] != "" &&
			(fields["nats-expected-last-subject-sequence-subject"] != ownerSubject || fields["nats-expected-last-subject-sequence"] != strconv.FormatUint(previous, 10)) {
			return nil, fmt.Errorf("owner revision batch %s names another ownership condition", batch)
		}
		members = append(members, publication)
	}
	ack, err := AcceptedAck(commit)
	if err != nil || ack.Count != len(members) || len(members) < 2 || members[len(members)-1].Wrote != commit.Wrote {
		return nil, fmt.Errorf("owner revision batch %s is incomplete or lacks its final acknowledgement: %+v, %v", batch, ack, err)
	}
	first, err := PairedReply(members[0])
	if err != nil || len(first.Header) != 0 || len(first.Data) != 0 || members[0].Wrote <= previousRead || first.Read >= members[1].Wrote {
		return nil, fmt.Errorf("owner revision batch %s first member was not causally accepted: %+v, %v", batch, first, err)
	}
	for _, member := range members[:len(members)-1] {
		fields, _ := WireHeaders(member.Header)
		if fields["nats-batch-commit"] != "" || member.Wrote >= commit.Wrote {
			return nil, fmt.Errorf("owner revision batch %s has an early or reordered commit", batch)
		}
	}
	return members, nil
}
