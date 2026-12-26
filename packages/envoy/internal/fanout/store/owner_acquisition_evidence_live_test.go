//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type acq129Context struct {
	Key   protocol.ContextKey
	State protocol.ContextState
}

type acq129ProtocolState struct {
	Applied   protocol.Position
	Contexts  []acq129Context
	Presence  map[string]time.Time
	Authority []listenerwire.FanoutAuthorityState
	LastPass  *protocol.Pass
	Cut       *protocol.Position
}

type acq129Fixture struct {
	Name                  string
	Provenance            string
	ScanSelectionVerified bool `json:"scan_selection_verified"`
	Before                acq129ProtocolState
	After                 acq129ProtocolState
	BeforeEntries         map[string][]byte
	ChangedEntries        map[string][]byte
	SeedCheckpoint        listenerwire.FanoutCheckpoint
	TargetCheckpoint      listenerwire.FanoutCheckpoint
	TargetCheckpointBytes []byte
	SeedSource            acq129Message
	TargetSource          acq129Message
	OriginalCheckpoint    acq129Message
	WitnessedCheckpoint   acq129Message
}

func acq129EncodeState(state acq129ProtocolState) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, c := range state.Contexts {
		value, ok := store.ContextStateValue(c.State, state.Presence[c.Key.Session])
		if !ok {
			return nil, errors.New("declared context has no state value")
		}
		body, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return nil, err
		}
		key := store.ContextPrefix(0) + c.Key.Session + "." + c.Key.Context
		if _, exists := out[key]; exists {
			return nil, errors.New("duplicate declared context")
		}
		out[key] = body
	}
	for _, a := range state.Authority {
		body, err := listenerwire.EncodeFanout(a)
		if err != nil {
			return nil, err
		}
		key := store.AuthorityKey(0, a.Project)
		if _, exists := out[key]; exists {
			return nil, errors.New("duplicate declared authority")
		}
		out[key] = body
	}
	return out, nil
}

func acq129Declare(t *testing.T, w *world, seed, target acq129Message) (out acq129Fixture, err error) {
	out.Name, out.Provenance = "declared-store-candidate", "complete before/after protocol state declared by the fresh store fixture; not captured history or scan selection"
	_, firstContext := mailbox(t, 0)
	first := protocol.ContextState{
		Status: listenerwire.FanoutContextStatusRegistered, Change: "00000000000000000000000000000001",
		Cut: seed.Sequence, Revision: 1, Epoch: 1, Parts: 1, Scope: testScope,
		Accepted: []string{}, Follows: []string{},
	}
	second := first
	second.Change, second.Revision = "00000000000000000000000000000002", 2
	out.Before = acq129ProtocolState{
		Applied: protocol.Position{StreamID: w.streamID(t, bus.Stream), Seq: seed.Sequence},
		Contexts: []acq129Context{
			{Key: protocol.ContextKey{Session: sid(0), Context: firstContext}, State: first},
			{Key: protocol.ContextKey{Session: sid(0), Context: ctxN(2)}, State: second},
		},
		Presence:  map[string]time.Time{},
		Authority: []listenerwire.FanoutAuthorityState{{Project: project, Keys: []string{"acme.before"}}},
	}
	first.Absence = time.Minute
	second.Status, second.RetiredSeq, second.Revision = listenerwire.FanoutContextStatusRetired, target.Sequence, 3
	second.Change = "00000000000000000000000000000003"
	out.After = acq129ProtocolState{
		Applied: protocol.Position{StreamID: out.Before.Applied.StreamID, Seq: target.Sequence},
		Contexts: []acq129Context{
			{Key: out.Before.Contexts[0].Key, State: first},
			{Key: out.Before.Contexts[1].Key, State: second},
		},
		Presence:  map[string]time.Time{},
		Authority: []listenerwire.FanoutAuthorityState{{Project: project, Keys: []string{"acme.after"}}},
	}
	out.BeforeEntries, err = acq129EncodeState(out.Before)
	if err != nil {
		return out, err
	}
	out.ChangedEntries, err = acq129EncodeState(out.After)
	if err != nil {
		return out, err
	}
	if len(out.BeforeEntries) != 3 || len(out.ChangedEntries) != 3 {
		return out, errors.New("declared fixture must encode both contexts and its authority")
	}
	for key, body := range out.ChangedEntries {
		if bytes.Equal(body, out.BeforeEntries[key]) {
			return out, fmt.Errorf("declared changed key %s did not change", key)
		}
	}
	out.SeedSource, out.TargetSource = seed, target
	out.SeedCheckpoint = w.checkpointAt(t, seed.Sequence)
	out.SeedCheckpoint.EndsFrontierAt = seed.Time
	out.TargetCheckpoint = out.SeedCheckpoint
	out.TargetCheckpoint.SourceSeq = target.Sequence
	out.TargetCheckpointBytes, err = listenerwire.EncodeFanout(out.TargetCheckpoint)
	return out, err
}

type acq129Phase struct {
	Name      string
	Started   time.Time
	Ended     time.Time
	Before    acq129Baseline
	After     acq129Baseline
	Error     string
	ReadError string
}

type acq129BatchAttempt struct {
	ID              string
	Members         []testnats.IngressPublish
	Opening         fanouttest.Exchange
	Terminal        fanouttest.Exchange
	Outcome         string
	Acknowledgement witnessBoundaryAck
}

type acq129Trial struct {
	Purpose              string
	AbsoluteMaxBytes     int64
	Started              time.Time
	Ended                time.Time
	Reset                acq129Reset
	CapacityBaseline     acq129Baseline
	Phases               []acq129Phase
	Trace                []fanouttest.Exchange
	Publishes            []testnats.IngressPublish
	RawPublishes         []testnats.Publish
	Attempts             []acq129BatchAttempt
	OwnerRevision        uint64
	Term                 uint64
	RecoveredCheckpoint  *listenerwire.FanoutCheckpoint
	RecoveredState       map[string][]byte
	Liveness             listenerwire.FanoutLiveness
	LivenessRevision     uint64
	Disposition          string
	FailureStage         string
	Error                string
	Teardown             string
	AcquisitionStopMark  int
	ActivationStartMark  int
	ActivationReturnMark int
	MeasuredTrace        []fanouttest.Exchange
}

func acq129Headers(block []byte) (map[string]string, error) {
	lines, err := (storedRecord{header: block}).lines()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range lines {
		key := strings.ToLower(line.name)
		if _, exists := out[key]; exists {
			return nil, errors.New("duplicate wire header")
		}
		out[key] = line.value
	}
	return out, nil
}

func acq129Reply(exchange fanouttest.Exchange) (fanouttest.Reply, error) {
	if len(exchange.Replies) != 1 {
		return fanouttest.Reply{}, fmt.Errorf("request %s at %d has %d answers", exchange.Subject, exchange.Wrote, len(exchange.Replies))
	}
	return exchange.Replies[0], nil
}

func acq129Ack(exchange fanouttest.Exchange) (witnessBoundaryAck, error) {
	var out witnessBoundaryAck
	reply, err := acq129Reply(exchange)
	if err != nil {
		return out, err
	}
	if len(reply.Header) != 0 {
		return out, errors.New("publish acknowledgement has a transport status/header")
	}
	if err := json.Unmarshal(reply.Data, &out); err != nil {
		return out, err
	}
	if len(out.Error) != 0 {
		return out, fmt.Errorf("publish refused: %s", reply.Data)
	}
	return out, nil
}

func acq129CapacityAnswer(exchange fanouttest.Exchange) bool {
	reply, err := acq129Reply(exchange)
	if err != nil || len(reply.Header) != 0 {
		return false
	}
	var response struct {
		Error *jetstream.APIError `json:"error"`
	}
	return json.Unmarshal(reply.Data, &response) == nil && response.Error != nil &&
		response.Error.ErrorCode == 10077 && strings.Contains(response.Error.Description, "maximum bytes exceeded")
}

func acq129EvidenceStage(trace []fanouttest.Exchange) (string, error) {
	stage := ""
	for _, exchange := range trace {
		if !acq129CapacityAnswer(exchange) {
			continue
		}
		name := ""
		switch exchange.Subject {
		case stateSubject(listenerwire.CheckpointKey(0)):
			name = "checkpoint-witness"
		case stateSubject(store.OwnerKey(0)):
			record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](exchange.Data)
			if err != nil {
				return "", err
			}
			if record.Phase == listenerwire.FanoutPhaseAcquiring {
				name = "TakeOwnerKey"
			} else if record.Phase == listenerwire.FanoutPhaseActive {
				name = "active-owner-write"
			}
		case native.CopyFenceSubject(0):
			name = "InstallCopyFence"
		case native.MailboxFenceSubject(0):
			name = "InstallMailboxFence"
		case store.ControlFenceSubject:
			name = "InstallControlFence"
		}
		if name == "" || stage != "" && stage != name {
			return "", errors.New("ambiguous capacity-failure stage")
		}
		stage = name
	}
	if stage == "" {
		return "", errors.New("no uniquely paired explicit maximum-bytes refusal")
	}
	return stage, nil
}

func acq129CheckAcquisition(ctx context.Context, w *world, trial *acq129Trial, baseline acq129Baseline, fixture acq129Fixture, contender *store.Contender, owner *store.Owner, activationStart, activationReturn int) error {
	checkpointSubject, ownerSubject := stateSubject(listenerwire.CheckpointKey(0)), stateSubject(store.OwnerKey(0))
	before, err := acq129Last(baseline, stateStream, checkpointSubject)
	if err != nil {
		return err
	}
	var reads, owners, witnesses []fanouttest.Exchange
	for _, e := range trial.Trace {
		switch e.Subject {
		case fanouttest.MessageGet(stateStream):
			var query struct {
				Last string `json:"last_by_subj"`
			}
			if json.Unmarshal(e.Data, &query) == nil && query.Last == checkpointSubject {
				reads = append(reads, e)
			}
		case ownerSubject:
			owners = append(owners, e)
		case checkpointSubject:
			witnesses = append(witnesses, e)
		}
	}
	if len(reads) != 1 || len(owners) != 2 || len(witnesses) != 2 {
		return fmt.Errorf("acquisition read/owner/witness counts=%d/%d/%d, want 1/2/2", len(reads), len(owners), len(witnesses))
	}
	readReply := witnessBoundaryReply(acq129TB(ctx), reads[0])
	var opening struct {
		Message *acq129Message      `json:"message"`
		Error   *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(readReply.Data, &opening); err != nil {
		return err
	}
	if opening.Error != nil || opening.Message == nil || !reflect.DeepEqual(*opening.Message, before) {
		return errors.New("opening checkpoint read differs from restored complete checkpoint")
	}
	acquiring := witnessBoundaryDecodeAck(acq129TB(ctx), witnessBoundaryReply(acq129TB(ctx), owners[0]).Data)
	active := witnessBoundaryDecodeAck(acq129TB(ctx), witnessBoundaryReply(acq129TB(ctx), owners[1]).Data)
	if acquiring.Stream != stateStream || acquiring.Sequence == 0 || active.Stream != stateStream || active.Sequence != owner.Revision() || active.Sequence <= acquiring.Sequence {
		return errors.New("owner acknowledgements name wrong stream or revisions")
	}
	for i, e := range owners {
		record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](e.Data)
		phase := listenerwire.FanoutPhaseAcquiring
		if i == 1 {
			phase = listenerwire.FanoutPhaseActive
		}
		if err != nil || record.Term != contender.Term() || record.Holder != holderB || record.Phase != phase {
			return errors.New("owner publication has wrong term, holder or phase")
		}
	}
	stateStreamBaseline, err := acq129StreamOf(baseline, stateStream)
	if err != nil {
		return err
	}
	var cfg jetstream.StreamConfig
	if err := json.Unmarshal(stateStreamBaseline.Config, &cfg); err != nil {
		return err
	}
	identity := cfg.Metadata[bus.StreamIDMetadataKey]
	beforeHeader := witnessBoundaryHeaders(acq129TB(ctx), before.Header)
	stored := strconv.FormatUint(fixture.OriginalCheckpoint.Sequence, 10)
	if beforeHeader["envoy-checkpoint-stored-seq"] != stored || beforeHeader["envoy-checkpoint-stream-id"] != identity || before.Sequence <= fixture.OriginalCheckpoint.Sequence || !bytes.Equal(before.Data, fixture.OriginalCheckpoint.Data) {
		return errors.New("restored checkpoint lost original provenance, complete body or current revision")
	}
	var batch string
	for i, e := range witnesses {
		header := witnessBoundaryHeaders(acq129TB(ctx), e.Header)
		if i == 0 {
			batch = header["nats-batch-id"]
		}
		if batch == "" || header["nats-batch-id"] != batch || header["nats-batch-sequence"] != strconv.Itoa(i+1) || header["nats-expected-stream"] != stateStream || header["envoy-checkpoint-stream-id"] != identity || header["envoy-checkpoint-stored-seq"] != stored || !bytes.Equal(e.Data, before.Data) {
			return errors.New("witness member lost complete bytes, batch position, stream or provenance")
		}
		if i == 0 {
			if header["nats-expected-last-subject-sequence"] != strconv.FormatUint(before.Sequence, 10) || header["nats-expected-last-subject-sequence-subject"] != "" || header["nats-batch-commit"] != "" {
				return errors.New("first witness member has wrong checkpoint condition or commits")
			}
		} else if header["nats-expected-last-subject-sequence"] != strconv.FormatUint(acquiring.Sequence, 10) || header["nats-expected-last-subject-sequence-subject"] != ownerSubject || header["nats-batch-commit"] != "1" {
			return errors.New("final witness member has wrong owner condition or commit")
		}
	}
	firstReply := witnessBoundaryReply(acq129TB(ctx), witnesses[0])
	if len(firstReply.Header) != 0 || len(firstReply.Data) != 0 {
		return errors.New("first witness answer is not empty")
	}
	witnessAck := witnessBoundaryDecodeAck(acq129TB(ctx), witnessBoundaryReply(acq129TB(ctx), witnesses[1]).Data)
	trial.RecoveredCheckpoint, _, err = owner.TakeoverCheckpoint()
	if err != nil {
		return err
	}
	_, witnessSequence, err := owner.TakeoverCheckpoint()
	if err != nil {
		return err
	}
	if trial.RecoveredCheckpoint == nil || !reflect.DeepEqual(*trial.RecoveredCheckpoint, fixture.SeedCheckpoint) || witnessAck.Stream != stateStream || witnessAck.Batch != batch || witnessAck.Count != 2 || witnessAck.Sequence != witnessSequence || witnessSequence <= before.Sequence {
		return errors.New("recovered checkpoint or final paired witness acknowledgement does not match")
	}
	trial.RecoveredState, err = owner.RecoveredState()
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(trial.RecoveredState, fixture.BeforeEntries) {
		return errors.New("recovered state differs from complete declared before state")
	}
	acquiringReply := witnessBoundaryReply(acq129TB(ctx), owners[0])
	activeReply := witnessBoundaryReply(acq129TB(ctx), owners[1])
	finalReply := witnessBoundaryReply(acq129TB(ctx), witnesses[1])
	if readReply.Read >= owners[0].Wrote || owners[0].Wrote >= acquiringReply.Read || acquiringReply.Read >= witnesses[0].Wrote || witnesses[0].Wrote >= firstReply.Read || firstReply.Read >= witnesses[1].Wrote || witnesses[1].Wrote >= finalReply.Read || finalReply.Read >= owners[1].Wrote || owners[1].Wrote >= activeReply.Read || owners[1].Wrote < activationStart || activeReply.Read >= activationReturn {
		return errors.New("checkpoint/acquiring/witness/active/return client positions are out of order")
	}
	actual, err := acq129Capture(ctx, w)
	if err != nil {
		return err
	}
	after, err := acq129Last(actual, stateStream, checkpointSubject)
	if err != nil {
		return err
	}
	afterHeader := witnessBoundaryHeaders(acq129TB(ctx), after.Header)
	if after.Sequence != witnessSequence || !bytes.Equal(after.Data, before.Data) || afterHeader["envoy-checkpoint-stored-seq"] != stored || afterHeader["envoy-checkpoint-stream-id"] != identity {
		return errors.New("stored witness readback changed provenance or complete body")
	}
	activeRecord, err := acq129Last(actual, stateStream, ownerSubject)
	if err != nil {
		return err
	}
	record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](activeRecord.Data)
	if err != nil {
		return err
	}
	if activeRecord.Sequence != owner.Revision() || record.ControlFenceSeq == nil || record.CopyFenceSeq != owner.CopyFence().Seq || record.MailboxFenceSeq != owner.MailboxFence().Seq || *record.ControlFenceSeq != owner.ControlFence().Seq {
		return errors.New("active owner readback does not name all three actual fence revisions")
	}
	for _, fence := range []store.Fence{owner.CopyFence(), owner.MailboxFence(), owner.ControlFence()} {
		message, err := acq129Last(actual, fence.Stream, fence.Subject)
		if err != nil {
			return err
		}
		version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](message.Data)
		if err != nil {
			return err
		}
		if message.Sequence != fence.Seq || version.Term != owner.Term() || version.Holder != holderB {
			return errors.New("fence readback differs from owner's term, holder or sequence")
		}
		var requests []fanouttest.Exchange
		for _, e := range trial.Trace {
			if e.Subject == fence.Subject {
				requests = append(requests, e)
			}
		}
		if len(requests) != 1 {
			return errors.New("fence request count is not one")
		}
		ack, err := acq129Ack(requests[0])
		if err != nil {
			return err
		}
		if ack.Stream != fence.Stream || ack.Sequence != fence.Seq {
			return errors.New("fence acknowledgement differs from stored readback")
		}
	}
	return nil
}

func acq129CollectIngress(tctx context.Context, ingress []*testnats.ClientIngress, starts []int) []testnats.IngressPublish {
	var out []testnats.IngressPublish
	for i, r := range ingress {
		out = append(out, r.Publishes(acq129TB(tctx))[starts[i]:]...)
	}
	slices.SortStableFunc(out, func(a, b testnats.IngressPublish) int { return a.At.Compare(b.At) })
	return out
}

func acq129TargetAttempts(trial *acq129Trial, fixture acq129Fixture, from int) error {
	expected := map[string][]byte{}
	for key, value := range fixture.ChangedEntries {
		expected[stateSubject(key)] = value
	}
	expected[stateSubject(listenerwire.CheckpointKey(0))] = fixture.TargetCheckpointBytes
	var ids []string
	groups := map[string][]testnats.IngressPublish{}
	for _, p := range trial.Publishes[from:] {
		batch := p.Header.Get("Nats-Batch-Id")
		if batch == "" {
			return errors.New("non-batch state write during target commit")
		}
		if _, ok := groups[batch]; !ok {
			ids = append(ids, batch)
		}
		groups[batch] = append(groups[batch], p)
	}
	if len(ids) == 0 || len(ids) > 5 {
		return errors.New("target commit has no batch or more than five production attempts")
	}
	keys := make([]string, 0, len(expected))
	for subject := range expected {
		if subject != stateSubject(listenerwire.CheckpointKey(0)) {
			keys = append(keys, subject)
		}
	}
	slices.Sort(keys)
	keys = append(keys, stateSubject(listenerwire.CheckpointKey(0)))
	for _, id := range ids {
		members := groups[id]
		var server string
		var client uint64
		for _, member := range members {
			if server == "" {
				server, client = member.Server, member.Client
			}
			if member.Server != server || member.Client != client {
				return errors.New("target batch spans ambiguous writers")
			}
			matched := 0
			for _, raw := range trial.RawPublishes {
				header, err := natsgo.DecodeHeadersMsg(raw.Header)
				if err != nil {
					return err
				}
				if header.Get("Nats-Batch-Id") != id || header.Get("Nats-Batch-Sequence") != member.Header.Get("Nats-Batch-Sequence") {
					continue
				}
				if raw.Subject != member.Subject || !reflect.DeepEqual(header, member.Header) {
					return errors.New("raw client and full ingress target headers disagree")
				}
				matched++
			}
			if matched != 1 {
				return errors.New("target member lacks unique raw client header")
			}
		}
		attempt := acq129BatchAttempt{ID: id, Members: members, Outcome: "unresolved"}
		trial.Attempts = append(trial.Attempts, attempt)
		index := len(trial.Attempts) - 1
		var opening, terminal []fanouttest.Exchange
		for _, e := range trial.Trace {
			header, err := acq129Headers(e.Header)
			if err != nil {
				return err
			}
			if header["nats-batch-id"] != id {
				continue
			}
			if header["nats-batch-sequence"] == "1" {
				opening = append(opening, e)
			}
			if header["nats-batch-commit"] == "1" {
				terminal = append(terminal, e)
			}
		}
		if len(opening) != 1 {
			return errors.New("target batch lacks unique opening exchange")
		}
		trial.Attempts[index].Opening = opening[0]
		if acq129CapacityAnswer(opening[0]) {
			if len(members) != 1 || len(terminal) != 0 {
				return errors.New("refused opening sent additional target members")
			}
			p := members[0]
			if p.Subject != keys[0] || !bytes.Equal(p.Data, expected[keys[0]]) || p.Header.Get("Nats-Batch-Sequence") != "1" ||
				p.Header.Get("Nats-Expected-Last-Subject-Sequence") != strconv.FormatUint(trial.OwnerRevision, 10) ||
				p.Header.Get("Nats-Expected-Last-Subject-Sequence-Subject") != stateSubject(store.OwnerKey(0)) ||
				p.Header.Get("Nats-Expected-Stream") != stateStream || p.Header.Get("Nats-Batch-Commit") != "" {
				return errors.New("refused target opening differs from declared first member")
			}
			trial.Attempts[index].Outcome = "maximum-bytes refusal"
			continue
		}
		if len(members) != len(keys) {
			return errors.New("target batch omits or duplicates a declared entry")
		}
		for i, p := range members {
			if p.Subject != keys[i] || !bytes.Equal(p.Data, expected[p.Subject]) || p.Header.Get("Nats-Batch-Sequence") != strconv.Itoa(i+1) || p.Header.Get("Nats-Expected-Stream") != stateStream || p.Header.Get("Nats-Expected-Last-Subject-Sequence") != strconv.FormatUint(trial.OwnerRevision, 10) || p.Header.Get("Nats-Expected-Last-Subject-Sequence-Subject") != stateSubject(store.OwnerKey(0)) || (p.Header.Get("Nats-Batch-Commit") == "1") != (i == len(keys)-1) {
				return errors.New("actual target batch differs from complete declared entries, order, owner revision or commit position")
			}
		}
		if len(opening) != 1 || len(terminal) != 1 {
			return errors.New("target batch lacks unique opening and terminal exchanges")
		}
		trial.Attempts[index].Opening, trial.Attempts[index].Terminal = opening[0], terminal[0]
		first, err := acq129Reply(opening[0])
		if err != nil {
			return err
		}
		if len(first.Header) != 0 || len(first.Data) != 0 || first.Read >= terminal[0].Wrote {
			return errors.New("target opening is not empty or does not precede commit")
		}
		if acq129CapacityAnswer(terminal[0]) {
			trial.Attempts[index].Outcome = "maximum-bytes refusal"
			continue
		}
		ack, err := acq129Ack(terminal[0])
		if err != nil {
			return err
		}
		if ack.Stream != stateStream || ack.Batch != id || ack.Count != len(keys) || ack.Sequence == 0 {
			return errors.New("target final acknowledgement names another batch")
		}
		trial.Attempts[index].Outcome, trial.Attempts[index].Acknowledgement = "admitted", ack
	}
	return nil
}

func acq129Readback(before, after acq129Baseline, fixture acq129Fixture, attempts []acq129BatchAttempt, admitted bool) error {
	left, err := acq129StreamOf(before, stateStream)
	if err != nil {
		return err
	}
	right, err := acq129StreamOf(after, stateStream)
	if err != nil {
		return err
	}
	if !acq129JSONEqual(left.Config, right.Config) || !left.Created.Equal(right.Created) {
		return errors.New("target commit changed stream configuration or creation")
	}
	if !admitted {
		if !reflect.DeepEqual(left.State, right.State) || !reflect.DeepEqual(left.Messages, right.Messages) {
			return errors.New("refused target changed committed state")
		}
		return nil
	}
	expected := map[string][]byte{}
	for key, body := range fixture.ChangedEntries {
		expected[stateSubject(key)] = body
	}
	expected[stateSubject(listenerwire.CheckpointKey(0))] = fixture.TargetCheckpointBytes
	if len(attempts) != 1 {
		return errors.New("admitted target lacks unique actual batch")
	}
	attempt := attempts[0]
	if attempt.Acknowledgement.Sequence != left.State.LastSeq+uint64(len(expected)) || right.State.LastSeq != attempt.Acknowledgement.Sequence {
		return errors.New("admitted target has wrong sequence interval")
	}
	for i, publish := range attempt.Members {
		message, err := acq129Last(after, stateStream, publish.Subject)
		if err != nil {
			return err
		}
		storedHeader, err := natsgo.DecodeHeadersMsg(message.Header)
		if err != nil {
			return err
		}
		if message.Sequence != left.State.LastSeq+uint64(i)+1 || !bytes.Equal(message.Data, expected[publish.Subject]) || !reflect.DeepEqual(storedHeader, publish.Header) {
			return fmt.Errorf("stored complete target entry differs in sequence, header or body on %s", publish.Subject)
		}
	}
	if right.State.Msgs != uint64(len(expected)+1) {
		return errors.New("admitted target retained an undeclared state subject or omitted a declared one")
	}
	for _, message := range left.Messages {
		if _, changed := expected[message.Subject]; changed {
			continue
		}
		actual, err := acq129Last(after, stateStream, message.Subject)
		if err != nil || !reflect.DeepEqual(actual, message) {
			return errors.New("target commit changed an undeclared state subject")
		}
	}
	return nil
}

func acq129HeaderBytes(header natsgo.Header) int {
	if len(header) == 0 {
		return 0
	}
	size := len("NATS/1.0\r\n\r\n")
	for key, values := range header {
		for _, value := range values {
			size += len(key) + len(": ") + len(value) + len("\r\n")
		}
	}
	return size
}

func acq129Durable(b acq129Baseline) (jetstream.ConsumerInfo, error) {
	s, err := acq129StreamOf(b, bus.Stream)
	if err != nil {
		return jetstream.ConsumerInfo{}, err
	}
	for _, c := range s.Consumers {
		if c.Info.Name == durable(0) {
			return c.Info, nil
		}
	}
	return jetstream.ConsumerInfo{}, errors.New("source durable missing")
}

func acq129TargetSafety(before, after acq129Baseline, source uint64, admitted bool) error {
	b, err := acq129Durable(before)
	if err != nil {
		return err
	}
	a, err := acq129Durable(after)
	if err != nil {
		return err
	}
	if admitted {
		if a.AckFloor.Stream != source || a.NumAckPending != 0 {
			return errors.New("admitted target did not acknowledge the real held source")
		}
	} else if a.AckFloor.Consumer != b.AckFloor.Consumer || a.AckFloor.Stream != b.AckFloor.Stream || a.NumAckPending != b.NumAckPending || a.Delivered.Consumer != b.Delivered.Consumer || a.Delivered.Stream != b.Delivered.Stream {
		return errors.New("refused target acknowledged or redelivered its real source")
	}
	return nil
}
