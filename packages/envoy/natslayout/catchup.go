package natslayout

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	intakestores "github.com/cybermonklabs/legion/packages/envoy/internal/intake/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type catchupTarget struct{ stream, durable string }

func catchupTargets() map[string]catchupTarget {
	targets := map[string]catchupTarget{
		topology.CatchupRequestsDurable:    {stream: topology.CatchupRequestsStream, durable: topology.CatchupRequestsDurable},
		topology.CatchupRetirementsDurable: {stream: bus.Stream, durable: topology.CatchupRetirementsDurable},
	}
	for _, stream := range []string{
		native.MailboxStream, bus.Stream, kvStream + native.ContextRecordsBucket, topology.CatchupRequestsStream,
		kvStream + native.TransfersBucket, kvStream + native.PositionsBucket, kvStream + topology.SenderBudgetBucket,
		topology.ControlStream,
	} {
		targets[stream] = catchupTarget{stream: stream}
	}
	return targets
}

func catchupStores() []string {
	return []string{topology.CatchupRequestsStream, kvStream + topology.SenderBudgetBucket}
}

func readsTransfers(call string) bool {
	get := jsAPI + "DIRECT.GET." + kvStream + native.TransfersBucket
	return slices.ContainsFunc(append(natsgrant.TransferReads(), get, get+".>"), func(read string) bool { return bus.SubjectContains(read, call) })
}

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
		if target.stream == kvStream+native.TransfersBucket && !readsTransfers(c.Call) {
			return fmt.Errorf("natslayout: the catch-up storage call %s is no read of %s, whose records the move tool alone writes", c.Call, c.Target)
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
		if verb == "MSG" || verb == "LEADER" || verb == "PEER" || verb == "DURABLE" {
			return at(5), at(6)
		}
		return at(4), at(5)
	}
	return "", ""
}

func catchupResponse(c CatchupStorageCall) Response {
	if c.Response == topology.ResponseStream {
		return streamedResponse
	}
	return Response{}
}
