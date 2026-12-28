package natslayout

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	intakestores "github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// catchupTarget is a store or a durable catch-up's storage calls may target: the stream it is on,
// and a durable's name.
type catchupTarget struct{ stream, durable string }

// catchupTargets are the targets of catch-up's storage calls by the name a row gives each: its
// nine stores, a bucket by its stream, and its two durables, each on the stream it reads.
func catchupTargets() map[string]catchupTarget {
	targets := map[string]catchupTarget{
		topology.CatchupRequestsDurable:    {stream: topology.CatchupRequestsStream, durable: topology.CatchupRequestsDurable},
		topology.CatchupRetirementsDurable: {stream: bus.Stream, durable: topology.CatchupRetirementsDurable},
	}
	for _, stream := range []string{
		native.MailboxStream, bus.Stream, kvStream + native.ContextRecordsBucket, topology.CatchupRequestsStream,
		kvStream + native.TransfersBucket, kvStream + native.PositionsBucket, kvStream + topology.SenderBudgetBucket,
		kvStream + native.PresenceBucket, topology.ControlStream,
	} {
		targets[stream] = catchupTarget{stream: stream}
	}
	return targets
}

// catchupStorageCalls are the calls that catch-up's storage makes today, each on the presence bucket: a
// put or a delete of any key, and the direct get of the one key at which the service keeps a record of
// itself.
func catchupStorageCalls() []CatchupStorageCall {
	bucket, keys := kvStream+native.PresenceBucket, kvKeys+native.PresenceBucket+"."
	return []CatchupStorageCall{
		{Call: keys + ">", Target: bucket, Response: topology.ResponseSingleton},
		{Call: jsAPI + "DIRECT.GET." + bucket + "." + keys + "_read_service", Target: bucket, Response: topology.ResponseSingleton},
	}
}

// catchupStores are the stores only catch-up's storage reaches, which the table holds as stores
// today's clients do not reach.
func catchupStores() []string {
	return []string{topology.CatchupRequestsStream, kvStream + native.TransfersBucket, kvStream + topology.SenderBudgetBucket}
}

// declaredCaptures are the subjects each stream of the table captures as this module declares it,
// with what in adds to catch-up's target streams: the notification stream's carried subjects, a
// bucket's keys, an object store's subjects, the subjects topology's table and the intake stores
// give their streams, and the control store's; none for a stream whose subjects none of them names.
func declaredCaptures(in Inputs) map[string][]string {
	captures := map[string][]string{bus.Stream: bus.StreamCarriedSubjects()}
	for _, st := range stores() {
		if bucket, ok := strings.CutPrefix(st.stream, kvStream); ok {
			captures[st.stream] = []string{kvKeys + bucket + ".>"}
		}
	}
	captures[topology.ControlStream] = slices.Clone(topology.ControlSubjects)
	for _, s := range topology.Declared() {
		if s.Stream != nil {
			captures[s.Name()] = slices.Clone(s.Config().Subjects)
		}
	}
	for _, s := range intakestores.Declared(intakestores.Copies) {
		switch {
		case s.Stream != nil:
			captures[s.Stream.Name] = slices.Clone(s.Stream.Subjects)
		case s.Object != nil:
			captures[objStream+s.Object.Bucket] = []string{objSubjects + s.Object.Bucket + ".>"}
		}
	}
	for stream, subjects := range in.CatchupStreamSubjects {
		captures[stream] = append(captures[stream], subjects...)
	}
	return captures
}

// checkCatchupStorage refuses catch-up's storage input where its rows or its added captures would
// carry what no call of catch-up's names, naming the row or the capture. An added capture is
// refused unless it is a subject of one of catch-up's target streams that is no bucket, when it
// overlaps a capture of another declared stream, and when it overlaps catch-up's census subject,
// which stays in the account it is published in, so no row, which lies inside a capture, reaches
// it. A row is refused with no call or no response type, when its target is none of catch-up's
// nine stores and two durables, when its call is a direct get of the control store, which sets
// no allow_direct and which catch-up reads at its leader alone, and when its call does not name
// its target: a JetStream API request or an acknowledgement whose stream is not its target's, or,
// for a durable, whose consumer is not the durable (jsNames), and any other call, a put or a
// stored publish, that no capture of its target's stream holds whole, which no durable's does.
func checkCatchupStorage(in Inputs) error {
	targets := catchupTargets()
	captures := declaredCaptures(in)
	for _, stream := range slices.Sorted(maps.Keys(in.CatchupStreamSubjects)) {
		if target, ok := targets[stream]; !ok || target.durable != "" || strings.HasPrefix(stream, kvStream) {
			return fmt.Errorf("natslayout: catch-up's input gives subjects of %q, which is none of catch-up's streams", stream)
		}
		for _, subject := range in.CatchupStreamSubjects[stream] {
			if subject == "" {
				return fmt.Errorf("natslayout: catch-up's input gives %s an empty subject", stream)
			}
			if natsgrant.SubjectsOverlap(subject, bus.CatchupCensusSubject) {
				return fmt.Errorf("natslayout: catch-up's input gives %s the subject %s, which reaches %s", stream, subject, bus.CatchupCensusSubject)
			}
			for _, other := range slices.Sorted(maps.Keys(captures)) {
				if other == stream {
					continue
				}
				if i := slices.IndexFunc(captures[other], func(c string) bool { return natsgrant.SubjectsOverlap(subject, c) }); i >= 0 {
					return fmt.Errorf("natslayout: catch-up's input gives %s the subject %s, which overlaps %s's capture %s", stream, subject, other, captures[other][i])
				}
			}
		}
	}
	for _, c := range in.CatchupStorageCalls {
		target, ok := targets[c.Target]
		switch {
		case c.Call == "":
			return fmt.Errorf("natslayout: a catch-up storage row of %s names no call", c.Target)
		case !ok:
			return fmt.Errorf("natslayout: the catch-up storage call %s targets %q, which is none of catch-up's stores and durables", c.Call, c.Target)
		case c.Response != topology.ResponseSingleton && c.Response != topology.ResponseStream:
			return fmt.Errorf("natslayout: the catch-up storage call %s of %s names no response type", c.Call, c.Target)
		}
		if get := jsAPI + "DIRECT.GET." + topology.ControlStream; natsgrant.SubjectsOverlap(c.Call, get) || natsgrant.SubjectsOverlap(c.Call, get+".>") {
			return fmt.Errorf("natslayout: the catch-up storage call %s of %s is a direct get of %s", c.Call, c.Target, topology.ControlStream)
		}
		if strings.HasPrefix(c.Call, jsAPI) || strings.HasPrefix(c.Call, jsAck) {
			if stream, consumer := jsNames(c.Call); stream != target.stream || (target.durable != "" && consumer != target.durable) {
				return fmt.Errorf("natslayout: the catch-up storage call %s does not name its target %s", c.Call, c.Target)
			}
			continue
		}
		if target.durable != "" || !slices.ContainsFunc(captures[target.stream], func(capture string) bool { return bus.SubjectContains(capture, c.Call) }) {
			return fmt.Errorf("natslayout: the catch-up storage call %s lies in no capture of its target %s", c.Call, c.Target)
		}
	}
	return nil
}

// jsNames are the stream and the consumer a JetStream API request or an acknowledgement names, at
// the tokens nats-server reads them from: an acknowledgement's $JS.ACK.<stream>.<consumer>.…; a
// direct get's stream; a stream request's stream after its verb, which MSG, LEADER and PEER take
// two tokens for; and a consumer request's stream and consumer after its verb, which MSG, LEADER
// and DURABLE take two tokens for. A name is "" where the subject holds none, or where a wildcard
// before it leaves open which token it is.
func jsNames(subject string) (stream, consumer string) {
	tokens := strings.Split(subject, ".")
	at := func(k int) string {
		if k >= len(tokens) || slices.ContainsFunc(tokens[:k], func(t string) bool { return t == "*" || t == ">" }) {
			return ""
		}
		return tokens[k]
	}
	if strings.HasPrefix(subject, jsAck) {
		return at(2), at(3)
	}
	if !strings.HasPrefix(subject, jsAPI) || len(tokens) < 4 {
		return "", ""
	}
	switch verb := tokens[3]; tokens[2] {
	case "DIRECT":
		if verb == "GET" {
			return at(4), ""
		}
	case "STREAM":
		if verb == "MSG" || verb == "LEADER" || verb == "PEER" {
			return at(5), ""
		}
		return at(4), ""
	case "CONSUMER":
		if verb == "MSG" || verb == "LEADER" || verb == "DURABLE" {
			return at(5), at(6)
		}
		return at(4), at(5)
	}
	return "", ""
}

// catchupResponse is the response the export of a catch-up storage call takes: a stream of
// responses where its row names one, and otherwise the zero response, nats-server's one answer,
// which every other single-answer crossing of the declaration takes, so an export another account
// shares keeps one response.
func catchupResponse(c CatchupStorageCall) Response {
	if c.Response == topology.ResponseStream {
		return streamedResponse
	}
	return Response{}
}
