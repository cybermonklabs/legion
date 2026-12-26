package fanouttest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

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

// AcquisitionEvidence pairs one replica's acquisition requests with their actual replies.
type AcquisitionEvidence struct {
	Owner             listenerwire.FanoutOwner    `json:"owner"`
	StreamID          string                      `json:"stream_identity"`
	WitnessAttempts   []AcquisitionWitnessAttempt `json:"witness_attempts"`
	AcquiringRevision uint64                      `json:"acquiring_revision"`
	ActiveRevision    uint64                      `json:"active_revision"`
	StoredSequence    uint64                      `json:"original_stored_sequence"`
	Opening           Exchange                    `json:"opening"`
	Acquiring         Exchange                    `json:"acquiring"`
	Active            Exchange                    `json:"active"`
	OwnerOpening      *Exchange                   `json:"owner_opening,omitempty"`
	proved            bool
	correlated        bool
}

// AcquisitionWitnessAttempt retains one accepted pair and the reads that explain its place.
type AcquisitionWitnessAttempt struct {
	CheckpointRead  Exchange            `json:"checkpoint_read"`
	Witnesses       [2]Exchange         `json:"witnesses"`
	WitnessOrigins  [2]CheckpointOrigin `json:"witness_origins"`
	Batch           string              `json:"batch"`
	WitnessSequence uint64              `json:"witness_sequence"`
	StateReads      []Exchange          `json:"state_reads,omitempty"`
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
	stream := "KV_" + native.FanoutBucket
	if baseline.Checkpoint.Stream != stream || baseline.Owner.Stream != stream {
		return AcquisitionEvidence{}, fmt.Errorf("stopped baseline does not name state stream %s", stream)
	}
	header := map[string]string{}
	for name, values := range baseline.Checkpoint.Header {
		if len(values) != 1 {
			return AcquisitionEvidence{}, fmt.Errorf("baseline header %s has %d values", name, len(values))
		}
		header[strings.ToLower(name)] = values[0]
	}
	out, err := correlateAcquisition(publications, partition, baseline.StreamID,
		acquisitionMessage{Subject: baseline.Checkpoint.Subject, Sequence: baseline.Checkpoint.StreamSequence, Data: baseline.Checkpoint.Data}, header,
		acquisitionMessage{Subject: baseline.Owner.Subject, Sequence: baseline.Owner.StreamSequence, Data: baseline.Owner.Data}, mark, returned, false)
	if err != nil {
		return out, err
	}
	for i := range out.WitnessAttempts[0].WitnessOrigins {
		out.WitnessAttempts[0].WitnessOrigins[i].Kind = "first-acquisition-preactivation-witness"
	}
	out.proved = true
	return out, nil
}

type acquisitionMessage struct {
	Subject  string `json:"subject"`
	Sequence uint64 `json:"seq"`
	Header   []byte `json:"hdrs"`
	Data     []byte `json:"data"`
}

func acquisitionRead(exchange Exchange, subject string) (acquisitionMessage, error) {
	reply, err := PairedReply(exchange)
	if err != nil {
		return acquisitionMessage{}, err
	}
	var read struct {
		Message *acquisitionMessage `json:"message"`
		Error   json.RawMessage     `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &read); err != nil || len(read.Error) != 0 || read.Message == nil || read.Message.Subject != subject || read.Message.Sequence == 0 {
		return acquisitionMessage{}, fmt.Errorf("invalid actual opening reply for %s: %q, %v", subject, reply.Data, err)
	}
	return *read.Message, nil
}

// LaterAcquisition proves every accepted witness pair and its causal state-read retry chain.
// It grants no preactivation frontier exclusion to any accepted member.
func LaterAcquisition(publications []Exchange, partition uint32, streamID string, mark, returned int) (AcquisitionEvidence, error) {
	stream := "KV_" + native.FanoutBucket
	ownerSubject := "$KV." + native.FanoutBucket + "." + store.OwnerKey(partition)
	checkpointSubject := "$KV." + native.FanoutBucket + "." + listenerwire.CheckpointKey(partition)
	var ownerOpening, checkpointOpening []Exchange
	for _, publication := range publications {
		if publication.Wrote < mark || publication.Wrote >= returned {
			continue
		}
		if publication.Subject == ownerSubject {
			break
		}
		if publication.Subject != "$JS.API.STREAM.MSG.GET."+stream {
			continue
		}
		var request struct {
			Last string `json:"last_by_subj"`
		}
		if json.Unmarshal(publication.Data, &request) != nil {
			continue
		}
		switch request.Last {
		case ownerSubject:
			ownerOpening = append(ownerOpening, publication)
		case checkpointSubject:
			checkpointOpening = append(checkpointOpening, publication)
		}
	}
	if len(ownerOpening) != 1 || len(checkpointOpening) != 1 {
		return AcquisitionEvidence{}, fmt.Errorf("later acquisition has owner_opening=%d checkpoint_opening=%d, want one actual read each", len(ownerOpening), len(checkpointOpening))
	}
	owner, err := acquisitionRead(ownerOpening[0], ownerSubject)
	if err != nil {
		return AcquisitionEvidence{}, err
	}
	checkpoint, err := acquisitionRead(checkpointOpening[0], checkpointSubject)
	if err != nil {
		return AcquisitionEvidence{}, err
	}
	header, err := WireHeaders(checkpoint.Header)
	if err != nil {
		return AcquisitionEvidence{}, err
	}
	out, err := correlateAcquisition(publications, partition, streamID, checkpoint, header, owner, mark, returned, true)
	out.OwnerOpening = &ownerOpening[0]
	if err != nil {
		return out, err
	}
	return out, nil
}

func correlateAcquisition(publications []Exchange, partition uint32, streamID string, checkpoint acquisitionMessage, checkpointHeader map[string]string, owner acquisitionMessage, mark, returned int, later bool) (AcquisitionEvidence, error) {
	var out AcquisitionEvidence
	stream := "KV_" + native.FanoutBucket
	checkpointSubject := "$KV." + native.FanoutBucket + "." + listenerwire.CheckpointKey(partition)
	ownerSubject := "$KV." + native.FanoutBucket + "." + store.OwnerKey(partition)
	prior, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](owner.Data)
	if err != nil || streamID == "" || checkpoint.Sequence == 0 || owner.Sequence == 0 || checkpoint.Subject != checkpointSubject || owner.Subject != ownerSubject {
		return out, fmt.Errorf("incomplete acquisition opening records: checkpoint=%+v owner=%+v, %v", checkpoint, owner, err)
	}
	var opening, witnesses []Exchange
	previous := -1
	for _, publication := range publications {
		if publication.Wrote < previous {
			return out, fmt.Errorf("acquisition publications are reordered at %d after %d", publication.Wrote, previous)
		}
		previous = publication.Wrote
	}
	out.StreamID = streamID
	foundAcquiring, foundActive := false, false
	for _, exchange := range publications {
		if exchange.Wrote < mark || exchange.Wrote >= returned {
			continue
		}
		if !foundAcquiring && checkpointReadRequest(exchange, stream, checkpointSubject) {
			opening = append(opening, exchange)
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
	if len(opening) != 1 || len(witnesses) < 2 || !later && len(witnesses) != 2 || !foundAcquiring || !foundActive {
		return out, fmt.Errorf("acquisition has opening_reads=%d witnesses=%d acquiring=%t active=%t", len(opening), len(witnesses), foundAcquiring, foundActive)
	}
	out.Opening = opening[0]
	connection := out.Acquiring.Connection
	replySubjects := map[string]bool{}
	checkConnection := func(exchange Exchange) error {
		if connection <= 0 || exchange.Connection != connection || exchange.ReplySubject == "" || exchange.Ambiguous || replySubjects[exchange.ReplySubject] {
			return fmt.Errorf("acquisition has mixed connections or reused reply subjects: connection=%d request=%+v", connection, exchange)
		}
		replySubjects[exchange.ReplySubject] = true
		return nil
	}
	for _, exchange := range []Exchange{out.Opening, out.Acquiring, out.Active} {
		if err := checkConnection(exchange); err != nil {
			return out, err
		}
	}
	if later {
		for _, publication := range publications {
			if publication.Wrote < mark || publication.Wrote >= out.Acquiring.Wrote || !checkpointReadRequest(publication, stream, ownerSubject) {
				continue
			}
			if err := checkConnection(publication); err != nil {
				return out, err
			}
			reply, err := PairedReply(publication)
			if err != nil || reply.Read >= out.Acquiring.Wrote {
				return out, fmt.Errorf("later acquisition owner read is not before acquiring: %v", err)
			}
		}
	}
	openingReply, err := PairedReply(out.Opening)
	if err != nil {
		return out, err
	}
	message, err := acquisitionRead(out.Opening, checkpointSubject)
	if err != nil {
		return out, err
	}
	headers, err := WireHeaders(message.Header)
	if err != nil {
		return out, err
	}
	if message.Sequence != checkpoint.Sequence || !bytes.Equal(message.Data, checkpoint.Data) || !maps.Equal(headers, checkpointHeader) {
		return out, fmt.Errorf("actual opening reply does not match the stopped checkpoint: %q", openingReply.Data)
	}
	out.StoredSequence = message.Sequence
	if stored := headers["envoy-checkpoint-stored-seq"]; stored != "" {
		if out.StoredSequence, err = strconv.ParseUint(stored, 10, 64); err != nil || out.StoredSequence == 0 {
			return out, fmt.Errorf("invalid original stored sequence %q", stored)
		}
	}
	if later && (out.StoredSequence > message.Sequence || headers["envoy-checkpoint-stream-id"] != "" && headers["envoy-checkpoint-stream-id"] != streamID) {
		return out, fmt.Errorf("later acquisition opening has unrelated checkpoint provenance")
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
	if acquiringAck.Stream != stream || activeAck.Stream != stream || acquiringAck.Sequence <= owner.Sequence || activeAck.Sequence <= acquiringAck.Sequence ||
		acquiringHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(owner.Sequence, 10) || activeHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(acquiringAck.Sequence, 10) ||
		acquiringHeader["nats-expected-last-subject-sequence-subject"] != "" || activeHeader["nats-expected-last-subject-sequence-subject"] != "" ||
		acquiringHeader["nats-expected-stream"] != "" && acquiringHeader["nats-expected-stream"] != stream || activeHeader["nats-expected-stream"] != "" && activeHeader["nats-expected-stream"] != stream {
		return out, fmt.Errorf("owner revision conditions do not match their real acknowledgements: acquiring=%+v active=%+v", acquiringAck, activeAck)
	}
	acquiringReply, _ := PairedReply(out.Acquiring)
	activeReply, _ := PairedReply(out.Active)
	if openingReply.Read >= out.Acquiring.Wrote || activeReply.Read >= returned {
		return out, fmt.Errorf("acquisition opening or activation lies outside its causal boundary")
	}
	origins, err := CheckpointOrigins(publications, checkpointSubject, mark, out.Active.Wrote+1)
	if err != nil {
		return out, err
	}
	checkpointRead, lastRead := out.Opening, acquiringReply.Read
	batches := map[string]bool{}
	for at := 0; at < len(witnesses); at += 2 {
		if at+1 >= len(witnesses) {
			return out, fmt.Errorf("acquisition ends with an incomplete witness pair")
		}
		attempt := AcquisitionWitnessAttempt{CheckpointRead: checkpointRead, Witnesses: [2]Exchange{witnesses[at], witnesses[at+1]}}
		var witnessHeaders [2]map[string]string
		for i, exchange := range attempt.Witnesses {
			if err := checkConnection(exchange); err != nil {
				return out, err
			}
			header, err := WireHeaders(exchange.Header)
			if err != nil {
				return out, err
			}
			witnessHeaders[i] = header
			if i == 0 {
				attempt.Batch = header["nats-batch-id"]
			}
			if attempt.Batch == "" || header["nats-batch-id"] != attempt.Batch || header["nats-batch-sequence"] != strconv.Itoa(i+1) ||
				header["nats-expected-stream"] != stream || header["envoy-checkpoint-stream-id"] != streamID || header["envoy-checkpoint-stored-seq"] != strconv.FormatUint(out.StoredSequence, 10) || !bytes.Equal(exchange.Data, checkpoint.Data) {
				return out, fmt.Errorf("witness member %d does not preserve complete checkpoint bytes and common conditions", i+1)
			}
		}
		if batches[attempt.Batch] {
			return out, fmt.Errorf("acquisition reuses witness batch %s", attempt.Batch)
		}
		batches[attempt.Batch] = true
		firstHeader, finalHeader := witnessHeaders[0], witnessHeaders[1]
		if firstHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(message.Sequence, 10) || firstHeader["nats-expected-last-subject-sequence-subject"] != "" || firstHeader["nats-batch-commit"] != "" ||
			finalHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(acquiringAck.Sequence, 10) || finalHeader["nats-expected-last-subject-sequence-subject"] != ownerSubject || finalHeader["nats-batch-commit"] != "1" {
			return out, fmt.Errorf("witness conditions do not fence the preceding checkpoint read and acquiring owner")
		}
		firstReply, err := PairedReply(attempt.Witnesses[0])
		if err != nil {
			return out, err
		}
		finalReply, err := PairedReply(attempt.Witnesses[1])
		if err != nil {
			return out, err
		}
		witnessAck, err := AcceptedAck(attempt.Witnesses[1])
		if err != nil {
			return out, err
		}
		attempt.WitnessSequence = witnessAck.Sequence
		if len(firstReply.Header) != 0 || len(firstReply.Data) != 0 || witnessAck.Stream != stream || witnessAck.Batch != attempt.Batch || witnessAck.Count != 2 || witnessAck.Sequence <= message.Sequence || activeAck.Sequence <= witnessAck.Sequence ||
			later && (witnessAck.Sequence < 2 || witnessAck.Sequence-1 <= message.Sequence || witnessAck.Sequence-1 <= acquiringAck.Sequence) {
			return out, fmt.Errorf("invalid paired witness replies: first=%+v final=%+v", firstReply, witnessAck)
		}
		if lastRead >= attempt.Witnesses[0].Wrote || firstReply.Read >= attempt.Witnesses[1].Wrote || finalReply.Read >= out.Active.Wrote {
			return out, fmt.Errorf("acquisition witness pair is not causally ordered after its read and before activation")
		}
		for i, witness := range attempt.Witnesses {
			matches := 0
			for _, origin := range origins {
				if samePublication(origin.Request, witness) && origin.Stream == stream && origin.StreamSequence == witnessAck.Sequence-uint64(1-i) &&
					len(origin.BatchMembers) == 2 && samePublication(origin.BatchMembers[0], attempt.Witnesses[0]) && samePublication(origin.BatchMembers[1], attempt.Witnesses[1]) {
					attempt.WitnessOrigins[i] = origin
					matches++
				}
			}
			if matches != 1 {
				return out, fmt.Errorf("witness pair lacks its exact complete atomic-batch origin")
			}
		}
		out.WitnessAttempts = append(out.WitnessAttempts, attempt)
		if later {
			nextWrite := out.Active.Wrote
			if at+2 < len(witnesses) {
				nextWrite = witnesses[at+2].Wrote
			}
			var rereads []Exchange
			for _, publication := range publications {
				if publication.Wrote <= attempt.Witnesses[1].Wrote || publication.Wrote >= nextWrite {
					continue
				}
				if checkpointReadRequest(publication, stream, checkpointSubject) {
					rereads = append(rereads, publication)
				}
				if publication.Subject == "$JS.API.DIRECT.GET."+stream {
					attempt.StateReads = append(attempt.StateReads, publication)
				}
			}
			out.WitnessAttempts[len(out.WitnessAttempts)-1].StateReads = attempt.StateReads
			retrying := at+2 < len(witnesses)
			if retrying && len(rereads) != 1 || !retrying && len(rereads) != 0 {
				return out, fmt.Errorf("accepted witness attempt has %d checkpoint rereads, retry=%t", len(rereads), retrying)
			}
			boundary := nextWrite
			if retrying {
				boundary = rereads[0].Wrote
			}
			if len(attempt.StateReads) == 0 {
				return out, fmt.Errorf("accepted witness attempt has no actual state response")
			}
			undecided := false
			for _, stateRead := range attempt.StateReads {
				if err := checkConnection(stateRead); err != nil {
					return out, err
				}
				again, err := acquisitionStateRead(stateRead, attempt, streamID, out.StoredSequence, finalReply.Read, boundary)
				if err != nil {
					return out, err
				}
				undecided = undecided || again
			}
			if undecided != retrying {
				return out, fmt.Errorf("state responses do not justify retry=%t", retrying)
			}
			if retrying {
				checkpointRead = rereads[0]
				if err := checkConnection(checkpointRead); err != nil {
					return out, err
				}
				reread, err := acquisitionRead(checkpointRead, checkpointSubject)
				if err != nil {
					return out, err
				}
				rereadHeaders, err := WireHeaders(reread.Header)
				if err != nil || reread.Sequence != witnessAck.Sequence || !bytes.Equal(reread.Data, checkpoint.Data) || !maps.Equal(rereadHeaders, finalHeader) {
					return out, fmt.Errorf("retry checkpoint read does not preserve its preceding accepted witness: %v", err)
				}
				message, lastRead = reread, checkpointRead.Replies[0].Read
			}
		}
	}
	checkpoints := 0
	for _, publication := range publications {
		if publication.Subject != checkpointSubject || publication.Wrote < mark || publication.Wrote > out.Active.Wrote {
			continue
		}
		if checkpoints >= len(witnesses) || !samePublication(publication, witnesses[checkpoints]) {
			return out, fmt.Errorf("unexplained preactivation checkpoint publication: %+v", publication)
		}
		checkpoints++
	}
	if checkpoints != len(witnesses) {
		return out, fmt.Errorf("preactivation checkpoint census has %d publications, want %d proved members", checkpoints, len(witnesses))
	}
	if later {
		for _, publication := range publications {
			if publication.Wrote < mark || publication.Wrote >= out.Active.Wrote {
				continue
			}
			matches := 0
			switch {
			case checkpointReadRequest(publication, stream, checkpointSubject):
				for _, attempt := range out.WitnessAttempts {
					if samePublication(publication, attempt.CheckpointRead) {
						matches++
					}
				}
			case publication.Subject == "$JS.API.DIRECT.GET."+stream:
				for _, attempt := range out.WitnessAttempts {
					for _, stateRead := range attempt.StateReads {
						if samePublication(publication, stateRead) {
							matches++
						}
					}
				}
			default:
				continue
			}
			if matches != 1 {
				return out, fmt.Errorf("unexplained or ambiguous acquisition read at %d", publication.Wrote)
			}
		}
	}
	out.correlated = true
	return out, nil
}

func checkpointReadRequest(exchange Exchange, stream, subject string) bool {
	var request struct {
		Last string `json:"last_by_subj"`
	}
	return exchange.Subject == "$JS.API.STREAM.MSG.GET."+stream && json.Unmarshal(exchange.Data, &request) == nil && request.Last == subject
}

func acquisitionStateRead(exchange Exchange, attempt AcquisitionWitnessAttempt, streamID string, stored uint64, precedingRead, boundary int) (bool, error) {
	stream := "KV_" + native.FanoutBucket
	checkpointSubject := attempt.Witnesses[1].Subject
	var request struct {
		Subjects []string `json:"multi_last"`
		Through  uint64   `json:"up_to_seq"`
	}
	if json.Unmarshal(exchange.Data, &request) != nil || request.Through != attempt.WitnessSequence || exchange.Wrote <= precedingRead ||
		exchange.Ambiguous || len(exchange.Replies) == 0 {
		return false, fmt.Errorf("state read does not follow its exact accepted witness")
	}
	asked := map[string]bool{}
	for _, subject := range request.Subjects {
		if subject == "" || asked[subject] {
			return false, fmt.Errorf("state read has an empty or repeated subject")
		}
		asked[subject] = true
	}
	if !asked[checkpointSubject] {
		return false, fmt.Errorf("state read omits its checkpoint witness")
	}
	answered := map[string]bool{}
	previous, previousAt := exchange.Wrote, exchange.WroteAt
	for i, reply := range exchange.Replies {
		status, fields, ok := bytes.Cut(reply.Header, []byte("\r\n"))
		if !ok || reply.Status != string(status) || reply.Read < previous || reply.Read >= boundary ||
			!previousAt.IsZero() && !reply.ReadAt.IsZero() && reply.ReadAt.Before(previousAt) {
			return false, fmt.Errorf("state response is ambiguous or outside its causal boundary")
		}
		ordinary := reply
		switch reply.Status {
		case "NATS/1.0":
		case "NATS/1.0 404 No Results", "NATS/1.0 204 EOB":
			ordinary.Status = "NATS/1.0"
			ordinary.Header = append([]byte("NATS/1.0\r\n"), fields...)
		default:
			return false, fmt.Errorf("state response has an unsupported transport status %q", reply.Status)
		}
		paired := exchange
		paired.Replies = []Reply{ordinary}
		if _, err := PairedReply(paired); err != nil {
			return false, err
		}
		header, err := WireHeaders(ordinary.Header)
		if err != nil {
			return false, err
		}
		previous, previousAt = reply.Read, reply.ReadAt
		switch reply.Status {
		case "NATS/1.0 404 No Results":
			if len(exchange.Replies) != 1 || len(reply.Data) != 0 || len(header) != 0 {
				return false, fmt.Errorf("undecided state response is not the single observed no-results answer")
			}
			return true, nil
		case "NATS/1.0 204 EOB":
			if i != len(exchange.Replies)-1 || len(reply.Data) != 0 || len(answered) != len(asked) ||
				header["nats-num-pending"] != "0" || header["nats-upto-sequence"] != strconv.FormatUint(attempt.WitnessSequence, 10) {
				return false, fmt.Errorf("state response lacks its complete witnessed terminator")
			}
			return false, nil
		}
		subject := header["nats-subject"]
		sequence, err := strconv.ParseUint(header["nats-sequence"], 10, 64)
		_, timeErr := time.Parse(time.RFC3339Nano, header["nats-time-stamp"])
		operation := header["kv-operation"]
		if !asked[subject] || answered[subject] || err != nil || sequence == 0 || sequence > attempt.WitnessSequence || timeErr != nil ||
			header["nats-stream"] != stream || operation != "" && operation != "DEL" && operation != "PURGE" {
			return false, fmt.Errorf("state response holds an unrelated, repeated or invalid message")
		}
		if subject == checkpointSubject {
			if sequence != attempt.WitnessSequence || !bytes.Equal(reply.Data, attempt.Witnesses[1].Data) || operation != "" ||
				header["envoy-checkpoint-stream-id"] != streamID || header["envoy-checkpoint-stored-seq"] != strconv.FormatUint(stored, 10) {
				return false, fmt.Errorf("state response does not preserve its complete checkpoint witness")
			}
			conditions, _ := WireHeaders(attempt.Witnesses[1].Header)
			for name, value := range conditions {
				if header[name] != value {
					return false, fmt.Errorf("state checkpoint response changes witness header %s", name)
				}
			}
		}
		answered[subject] = true
	}
	return false, fmt.Errorf("state response has no successful terminator")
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

// CheckpointOrigins accounts for every checkpoint publication in the bounded complete census.
// Batch-derived sequences identify accepted members; they do not synthesize raw deliveries.
func CheckpointOrigins(publications []Exchange, subject string, from, through int) ([]CheckpointOrigin, error) {
	census, err := CensusCheckpointPublications(publications, subject, from, through)
	if err != nil {
		return nil, err
	}
	if len(census.Incomplete) != 0 {
		return nil, fmt.Errorf("incomplete checkpoint publication: %s", census.Incomplete[0].Error)
	}
	return census.Accepted, nil
}

// IncompleteCheckpoint preserves a request and every observed late or ambiguous reply.
type IncompleteCheckpoint struct {
	Request Exchange `json:"request"`
	Error   string   `json:"error"`
}

// CheckpointPublicationCensus separates proved acceptance from unresolved publications.
type CheckpointPublicationCensus struct {
	Accepted   []CheckpointOrigin     `json:"accepted"`
	Incomplete []IncompleteCheckpoint `json:"incomplete"`
}

// CensusCheckpointPublications retains every checkpoint request below the frozen relay mark.
// Replies outside that mark stay in incomplete evidence rather than proving nonacceptance.
func CensusCheckpointPublications(publications []Exchange, subject string, from, through int) (CheckpointPublicationCensus, error) {
	var out CheckpointPublicationCensus
	var failures []error
	byBatch := map[string][]Exchange{}
	for _, publication := range publications {
		header, err := WireHeaders(publication.Header)
		if err != nil {
			failures = append(failures, fmt.Errorf("publication at %d: %w", publication.Wrote, err))
			continue
		}
		if batch := header["nats-batch-id"]; batch != "" {
			byBatch[batch] = append(byBatch[batch], publication)
		}
	}
	previous := -1
	for _, publication := range publications {
		if publication.Wrote < previous {
			failures = append(failures, fmt.Errorf("checkpoint publications are reordered at %d after %d", publication.Wrote, previous))
		}
		previous = publication.Wrote
	}
	for _, publication := range publications {
		if publication.Subject != subject || publication.Wrote < from || publication.Wrote >= through {
			continue
		}
		origin, err := checkpointOrigin(publication, byBatch, from, through)
		if err != nil {
			out.Incomplete = append(out.Incomplete, IncompleteCheckpoint{Request: publication, Error: err.Error()})
		} else {
			out.Accepted = append(out.Accepted, origin)
		}
	}
	return out, errors.Join(failures...)
}

func checkpointOrigin(publication Exchange, byBatch map[string][]Exchange, from, through int) (CheckpointOrigin, error) {
	header, err := WireHeaders(publication.Header)
	if err != nil {
		return CheckpointOrigin{}, err
	}
	batch := header["nats-batch-id"]
	if batch == "" {
		ack, err := AcceptedAck(publication)
		if err != nil {
			return CheckpointOrigin{}, err
		}
		if publication.Replies[0].Read >= through {
			return CheckpointOrigin{}, fmt.Errorf("checkpoint acceptance lies outside the observation boundary")
		}
		return CheckpointOrigin{Kind: "accepted-checkpoint", Stream: ack.Stream, StreamSequence: ack.Sequence, Request: publication, Acceptance: publication, accepted: true}, nil
	}
	var members []Exchange
	memberIndex := -1
	for _, candidate := range byBatch[batch] {
		fields, err := WireHeaders(candidate.Header)
		if err != nil {
			return CheckpointOrigin{}, err
		}
		if candidate.Connection != publication.Connection || fields["nats-expected-stream"] != header["nats-expected-stream"] ||
			fields["nats-batch-sequence"] != strconv.Itoa(len(members)+1) || candidate.Wrote < from || candidate.Wrote >= through ||
			len(members) > 0 && candidate.Wrote < members[len(members)-1].Wrote {
			return CheckpointOrigin{}, fmt.Errorf("checkpoint batch %s has an unrelated, reordered or out-of-bound member", batch)
		}
		if samePublication(candidate, publication) {
			memberIndex = len(members)
		}
		members = append(members, candidate)
	}
	if len(members) == 0 || memberIndex < 0 {
		return CheckpointOrigin{}, fmt.Errorf("checkpoint batch %s has no exact captured member", batch)
	}
	final := members[len(members)-1]
	ack, err := AcceptedAck(final)
	if err != nil || ack.Batch != batch || ack.Count != len(members) || ack.Sequence < uint64(len(members)) {
		return CheckpointOrigin{}, fmt.Errorf("checkpoint batch %s lacks its complete acceptance: %+v, %v", batch, ack, err)
	}
	if final.Replies[0].Read >= through {
		return CheckpointOrigin{}, fmt.Errorf("checkpoint batch %s acceptance lies outside the observation boundary", batch)
	}
	for i, member := range members[:len(members)-1] {
		fields, _ := WireHeaders(member.Header)
		if fields["nats-batch-commit"] != "" {
			return CheckpointOrigin{}, fmt.Errorf("checkpoint batch %s commits before its last member", batch)
		}
		if i == 0 || member.ReplySubject != "" {
			reply, err := PairedReply(member)
			if err != nil || len(reply.Header) != 0 || len(reply.Data) != 0 || reply.Read >= members[i+1].Wrote {
				return CheckpointOrigin{}, fmt.Errorf("checkpoint batch %s has an unproved member reply: %+v, %v", batch, reply, err)
			}
		}
	}
	return CheckpointOrigin{Kind: "accepted-checkpoint-batch-member", Stream: ack.Stream, StreamSequence: ack.Sequence - uint64(len(members)-1-memberIndex), Request: publication, Acceptance: final, BatchMembers: members, accepted: true}, nil
}

// DistinguishFirstWitnesses labels only both exact origins proved by FirstAcquisition.
// All other origins, including byte-identical writes of a later acquisition, stay checked.
func DistinguishFirstWitnesses(origins []CheckpointOrigin, acquisition AcquisitionEvidence) error {
	if !acquisition.proved || len(acquisition.WitnessAttempts) != 1 {
		return fmt.Errorf("no proved exact first-acquisition pair")
	}
	if err := MatchAcquisitionWitnesses(origins, acquisition); err != nil {
		return err
	}
	for i := range origins {
		for _, witness := range acquisition.WitnessAttempts[0].WitnessOrigins {
			if origins[i].Stream == witness.Stream && origins[i].StreamSequence == witness.StreamSequence && samePublication(origins[i].Request, witness.Request) {
				origins[i].Kind = witness.Kind
			}
		}
	}
	return nil
}

// MatchAcquisitionWitnesses requires every exact accepted member of every proved attempt once.
// It does not label or exclude later acquisitions.
func MatchAcquisitionWitnesses(origins []CheckpointOrigin, acquisition AcquisitionEvidence) error {
	if !acquisition.correlated || acquisition.StreamID == "" || len(acquisition.WitnessAttempts) == 0 {
		return fmt.Errorf("no correlated acquisition stream and witness attempts")
	}
	for _, attempt := range acquisition.WitnessAttempts {
		if attempt.Batch == "" || attempt.WitnessSequence < 2 {
			return fmt.Errorf("acquisition has an incomplete witness attempt")
		}
		var matched [2]int
		for _, origin := range origins {
			for member, witness := range attempt.WitnessOrigins {
				if origin.Stream != witness.Stream || origin.StreamSequence != witness.StreamSequence || !samePublication(origin.Request, witness.Request) {
					continue
				}
				if !origin.accepted || !samePublication(origin.Acceptance, witness.Acceptance) || len(origin.BatchMembers) != 2 ||
					!samePublication(origin.BatchMembers[0], attempt.Witnesses[0]) || !samePublication(origin.BatchMembers[1], attempt.Witnesses[1]) {
					return fmt.Errorf("acquisition witness origin has unrelated acceptance or batch members")
				}
				matched[member]++
			}
		}
		if matched != [2]int{1, 1} {
			return fmt.Errorf("acquisition requires every exact witness origin once: batch=%s matched=%v", attempt.Batch, matched)
		}
	}
	return nil
}
