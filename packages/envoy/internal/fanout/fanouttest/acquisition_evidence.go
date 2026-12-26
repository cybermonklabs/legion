package fanouttest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// AcquisitionBaseline is the stopped owner's leader-read checkpoint and owner record.
type AcquisitionBaseline struct {
	StreamID   string   `json:"stream_identity"`
	Checkpoint RawWrite `json:"checkpoint"`
	Owner      RawWrite `json:"owner"`
}

// AcquisitionEvidence pairs the first acquisition's wire requests with their actual replies.
type AcquisitionEvidence struct {
	Owner             listenerwire.FanoutOwner `json:"owner"`
	AcquiringRevision uint64                   `json:"acquiring_revision"`
	ActiveRevision    uint64                   `json:"active_revision"`
	StoredSequence    uint64                   `json:"original_stored_sequence"`
	WitnessSequence   uint64                   `json:"witness_sequence"`
	Opening           Exchange                 `json:"opening"`
	Acquiring         Exchange                 `json:"acquiring"`
	Witnesses         [2]Exchange              `json:"witnesses"`
	Active            Exchange                 `json:"active"`
	Batch             string                   `json:"batch"`
}

// WireHeaders decodes a complete raw NATS header block without merging repeated fields.
func WireHeaders(block []byte) (map[string]string, error) {
	header := map[string]string{}
	if len(block) == 0 {
		return header, nil
	}
	if !bytes.HasPrefix(block, []byte("NATS/1.0\r\n")) || !bytes.HasSuffix(block, []byte("\r\n\r\n")) {
		return nil, fmt.Errorf("invalid raw NATS header block %q", block)
	}
	for _, line := range strings.Split(string(block[len("NATS/1.0\r\n"):len(block)-len("\r\n")]), "\r\n") {
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		name = strings.ToLower(name)
		if _, repeated := header[name]; !ok || repeated {
			return nil, fmt.Errorf("invalid or repeated raw header %q in %q", line, block)
		}
		header[name] = strings.TrimSpace(value)
	}
	return header, nil
}

// PairedReply requires the one response matched to this connection's exact reply subject.
func PairedReply(exchange Exchange) (Reply, error) {
	if exchange.Connection <= 0 || exchange.ReplySubject == "" || exchange.Ambiguous || len(exchange.Replies) != 1 {
		return Reply{}, fmt.Errorf("request connection=%d subject=%s reply_subject=%s ambiguous=%t write=%d has %d paired replies", exchange.Connection, exchange.Subject, exchange.ReplySubject, exchange.Ambiguous, exchange.Wrote, len(exchange.Replies))
	}
	reply := exchange.Replies[0]
	status, _, _ := bytes.Cut(reply.Header, []byte("\r\n"))
	if reply.Read <= exchange.Wrote || !exchange.WroteAt.IsZero() && !reply.ReadAt.IsZero() && reply.ReadAt.Before(exchange.WroteAt) ||
		reply.Status != "" && reply.Status != "NATS/1.0" || len(reply.Header) != 0 && string(status) != "NATS/1.0" {
		return Reply{}, fmt.Errorf("request connection=%d subject=%s write=%d has a transport-status or noncausal reply at %d: status=%q header=%q", exchange.Connection, exchange.Subject, exchange.Wrote, reply.Read, reply.Status, reply.Header)
	}
	return reply, nil
}

// WriteAck is a real JetStream publish or atomic-batch acknowledgement.
type WriteAck struct {
	Stream   string          `json:"stream"`
	Sequence uint64          `json:"seq"`
	Batch    string          `json:"batch"`
	Count    int             `json:"count"`
	Error    json.RawMessage `json:"error,omitempty"`
}

// AcceptedAck decodes this request's single paired successful acknowledgement.
func AcceptedAck(exchange Exchange) (WriteAck, error) {
	reply, err := PairedReply(exchange)
	if err != nil {
		return WriteAck{}, err
	}
	var ack WriteAck
	if err := json.Unmarshal(reply.Data, &ack); err != nil || len(ack.Error) != 0 || ack.Stream == "" || ack.Sequence == 0 {
		return ack, fmt.Errorf("invalid acknowledgement for %s at %d: %q, %v", exchange.Subject, exchange.Wrote, reply.Data, err)
	}
	header, err := WireHeaders(exchange.Header)
	if err != nil {
		return ack, err
	}
	if expected := header["nats-expected-stream"]; expected != "" && expected != ack.Stream {
		return ack, fmt.Errorf("acknowledgement stream %s differs from request condition %s", ack.Stream, expected)
	}
	if batch := header["nats-batch-id"]; batch != "" {
		count, err := strconv.Atoi(header["nats-batch-sequence"])
		if err != nil || count < 1 || header["nats-batch-commit"] != "1" || ack.Batch != batch || ack.Count != count {
			return ack, fmt.Errorf("acknowledgement does not match committing batch request: header=%q acknowledgement=%+v", exchange.Header, ack)
		}
	} else if ack.Batch != "" || ack.Count != 0 {
		return ack, fmt.Errorf("ordinary request received an unrelated batch acknowledgement: %+v", ack)
	}
	return ack, nil
}

// FirstAcquisition requires the complete SocketTrace.Publications census after mark and
// correlates the first acquiring/active owner pair, never a later matching takeover.
func FirstAcquisition(publications []Exchange, partition uint32, baseline AcquisitionBaseline, mark, returned int) (AcquisitionEvidence, error) {
	var out AcquisitionEvidence
	stream := "KV_" + native.FanoutBucket
	checkpointSubject := "$KV." + native.FanoutBucket + "." + listenerwire.CheckpointKey(partition)
	ownerSubject := "$KV." + native.FanoutBucket + "." + store.OwnerKey(partition)
	prior, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](baseline.Owner.Data)
	if err != nil || baseline.StreamID == "" || baseline.Checkpoint.StreamSequence == 0 || baseline.Owner.StreamSequence == 0 || baseline.Checkpoint.Subject != checkpointSubject || baseline.Owner.Subject != ownerSubject {
		return out, fmt.Errorf("incomplete stopped baseline: %+v, %v", baseline, err)
	}
	var opening []Exchange
	var witnesses []Exchange
	foundAcquiring, foundActive := false, false
	for _, exchange := range publications {
		if exchange.Wrote < mark || exchange.Wrote >= returned {
			continue
		}
		if !foundAcquiring && exchange.Subject == "$JS.API.STREAM.MSG.GET."+stream {
			var request struct {
				Last string `json:"last_by_subj"`
			}
			if json.Unmarshal(exchange.Data, &request) == nil && request.Last == checkpointSubject {
				opening = append(opening, exchange)
			}
		}
		if exchange.Subject == ownerSubject {
			record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](exchange.Data)
			if err != nil {
				return out, fmt.Errorf("decode acquisition owner request: %w", err)
			}
			if !foundAcquiring {
				if record.Phase != listenerwire.FanoutPhaseAcquiring || record.Term <= prior.Term || record.Holder == prior.Holder {
					return out, fmt.Errorf("first owner write is not the new acquisition: %+v, stopped %+v", record, prior)
				}
				out.Acquiring, out.Owner, foundAcquiring = exchange, record, true
			} else if !foundActive {
				if record.Phase != listenerwire.FanoutPhaseActive || record.Term != out.Owner.Term || record.Holder != out.Owner.Holder {
					return out, fmt.Errorf("first post-acquiring owner write is not its activation: %+v", record)
				}
				out.Active, out.Owner, foundActive = exchange, record, true
			}
		}
		if foundAcquiring && !foundActive && exchange.Subject == checkpointSubject {
			witnesses = append(witnesses, exchange)
		}
	}
	if len(opening) != 1 || len(witnesses) != 2 || !foundAcquiring || !foundActive {
		return out, fmt.Errorf("first acquisition has opening_reads=%d witnesses=%d acquiring=%t active=%t", len(opening), len(witnesses), foundAcquiring, foundActive)
	}
	out.Opening, out.Witnesses = opening[0], [2]Exchange{witnesses[0], witnesses[1]}
	connection := out.Acquiring.Connection
	replySubjects := map[string]bool{}
	for _, exchange := range []Exchange{out.Opening, out.Acquiring, out.Witnesses[0], out.Witnesses[1], out.Active} {
		if connection <= 0 || exchange.Connection != connection || replySubjects[exchange.ReplySubject] {
			return out, fmt.Errorf("first acquisition has mixed connections or reused reply subjects: connection=%d request=%+v", connection, exchange)
		}
		replySubjects[exchange.ReplySubject] = true
	}
	openingReply, err := PairedReply(out.Opening)
	if err != nil {
		return out, err
	}
	var read struct {
		Message *struct {
			Subject  string `json:"subject"`
			Sequence uint64 `json:"seq"`
			Header   []byte `json:"hdrs"`
			Data     []byte `json:"data"`
		} `json:"message"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(openingReply.Data, &read); err != nil || len(read.Error) != 0 || read.Message == nil {
		return out, fmt.Errorf("invalid actual opening reply %q: %v", openingReply.Data, err)
	}
	message := read.Message
	headers, err := WireHeaders(message.Header)
	if err != nil {
		return out, err
	}
	baselineHeaders := map[string]string{}
	for name, values := range baseline.Checkpoint.Header {
		if len(values) != 1 {
			return out, fmt.Errorf("baseline header %s has %d values", name, len(values))
		}
		baselineHeaders[strings.ToLower(name)] = values[0]
	}
	if message.Subject != checkpointSubject || message.Sequence != baseline.Checkpoint.StreamSequence || !bytes.Equal(message.Data, baseline.Checkpoint.Data) || !maps.Equal(headers, baselineHeaders) {
		return out, fmt.Errorf("actual opening reply does not match the stopped checkpoint: %q", openingReply.Data)
	}
	out.StoredSequence = message.Sequence
	if stored := headers["envoy-checkpoint-stored-seq"]; stored != "" {
		if out.StoredSequence, err = strconv.ParseUint(stored, 10, 64); err != nil || out.StoredSequence == 0 {
			return out, fmt.Errorf("invalid original stored sequence %q", stored)
		}
	}
	acquiringAck, err := AcceptedAck(out.Acquiring)
	if err != nil {
		return out, err
	}
	activeAck, err := AcceptedAck(out.Active)
	if err != nil {
		return out, err
	}
	out.AcquiringRevision, out.ActiveRevision = acquiringAck.Sequence, activeAck.Sequence
	acquiringHeader, err := WireHeaders(out.Acquiring.Header)
	if err != nil {
		return out, err
	}
	activeHeader, err := WireHeaders(out.Active.Header)
	if err != nil {
		return out, err
	}
	if acquiringAck.Stream != stream || activeAck.Stream != stream || acquiringAck.Sequence <= baseline.Owner.StreamSequence || activeAck.Sequence <= acquiringAck.Sequence ||
		acquiringHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(baseline.Owner.StreamSequence, 10) || activeHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(acquiringAck.Sequence, 10) ||
		acquiringHeader["nats-expected-last-subject-sequence-subject"] != "" || activeHeader["nats-expected-last-subject-sequence-subject"] != "" ||
		acquiringHeader["nats-expected-stream"] != "" && acquiringHeader["nats-expected-stream"] != stream || activeHeader["nats-expected-stream"] != "" && activeHeader["nats-expected-stream"] != stream {
		return out, fmt.Errorf("owner revision conditions do not match their real acknowledgements: acquiring=%+v active=%+v", acquiringAck, activeAck)
	}
	var witnessHeaders [2]map[string]string
	for i, exchange := range out.Witnesses {
		header, err := WireHeaders(exchange.Header)
		if err != nil {
			return out, err
		}
		witnessHeaders[i] = header
		if i == 0 {
			out.Batch = header["nats-batch-id"]
		}
		if out.Batch == "" || header["nats-batch-id"] != out.Batch || header["nats-batch-sequence"] != strconv.Itoa(i+1) ||
			header["nats-expected-stream"] != stream || header["envoy-checkpoint-stream-id"] != baseline.StreamID || header["envoy-checkpoint-stored-seq"] != strconv.FormatUint(out.StoredSequence, 10) || !bytes.Equal(exchange.Data, message.Data) {
			return out, fmt.Errorf("witness member %d does not preserve complete stopped bytes and common conditions: %+v", i+1, exchange)
		}
	}
	firstHeader, finalHeader := witnessHeaders[0], witnessHeaders[1]
	if firstHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(message.Sequence, 10) || firstHeader["nats-expected-last-subject-sequence-subject"] != "" || firstHeader["nats-batch-commit"] != "" ||
		finalHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(acquiringAck.Sequence, 10) || finalHeader["nats-expected-last-subject-sequence-subject"] != ownerSubject || finalHeader["nats-batch-commit"] != "1" {
		return out, fmt.Errorf("witness conditions do not fence the current checkpoint and acquiring owner")
	}
	firstReply, err := PairedReply(out.Witnesses[0])
	if err != nil {
		return out, err
	}
	finalReply, err := PairedReply(out.Witnesses[1])
	if err != nil {
		return out, err
	}
	witnessAck, err := AcceptedAck(out.Witnesses[1])
	if err != nil {
		return out, err
	}
	out.WitnessSequence = witnessAck.Sequence
	if len(firstReply.Header) != 0 || len(firstReply.Data) != 0 || witnessAck.Stream != stream || witnessAck.Batch != out.Batch || witnessAck.Count != 2 || witnessAck.Sequence <= message.Sequence || activeAck.Sequence <= witnessAck.Sequence {
		return out, fmt.Errorf("invalid paired witness replies: first=%+v final=%+v", firstReply, witnessAck)
	}
	acquiringReply, _ := PairedReply(out.Acquiring)
	activeReply, _ := PairedReply(out.Active)
	if openingReply.Read >= out.Acquiring.Wrote || out.Acquiring.Wrote >= acquiringReply.Read || acquiringReply.Read >= out.Witnesses[0].Wrote ||
		out.Witnesses[0].Wrote >= firstReply.Read || firstReply.Read >= out.Witnesses[1].Wrote || out.Witnesses[1].Wrote >= finalReply.Read || finalReply.Read >= out.Active.Wrote || out.Active.Wrote >= activeReply.Read || activeReply.Read >= returned {
		return out, fmt.Errorf("first acquisition client positions are not opening/acquiring/witness/active order: %+v", out)
	}
	checkpoints := 0
	for _, publication := range publications {
		if publication.Subject != checkpointSubject || publication.Wrote < mark || publication.Wrote > out.Active.Wrote {
			continue
		}
		if checkpoints >= len(out.Witnesses) || !samePublication(publication, out.Witnesses[checkpoints]) {
			return out, fmt.Errorf("unexplained preactivation checkpoint publication: %+v", publication)
		}
		checkpoints++
	}
	if checkpoints != len(out.Witnesses) {
		return out, fmt.Errorf("preactivation checkpoint census has %d publications, want exactly both proven witnesses", checkpoints)
	}
	return out, nil
}

func samePublication(a, b Exchange) bool {
	if a.Subject != b.Subject || a.Connection != b.Connection || a.ReplySubject != b.ReplySubject || a.Ambiguous != b.Ambiguous ||
		a.Wrote != b.Wrote || !a.WroteAt.Equal(b.WroteAt) || !bytes.Equal(a.Header, b.Header) || !bytes.Equal(a.Data, b.Data) || len(a.Replies) != len(b.Replies) {
		return false
	}
	for i, reply := range a.Replies {
		other := b.Replies[i]
		if reply.Status != other.Status || reply.Read != other.Read || !reply.ReadAt.Equal(other.ReadAt) || !bytes.Equal(reply.Header, other.Header) || !bytes.Equal(reply.Data, other.Data) {
			return false
		}
	}
	return true
}
