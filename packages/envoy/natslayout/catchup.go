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

func catchupStorageInputs() (Inputs, error) {
	publish := natsgrant.CatchupStore().Publish
	in := Inputs{
		CatchupStorageCalls:   make([]CatchupStorageCall, 0, len(publish)),
		CatchupStreamSubjects: map[string][]string{},
	}
	captures := declaredCaptures(Inputs{})
	targets := catchupTargets()
	for _, subject := range publish {
		stream, _ := jsNames(subject)
		switch {
		case strings.HasPrefix(subject, kvKeys):
			bucket, _, _ := strings.Cut(strings.TrimPrefix(subject, kvKeys), ".")
			stream = kvStream + bucket
		case strings.HasPrefix(subject, native.SessionListPrefix),
			strings.HasPrefix(subject, native.DeadLetterPrefix),
			strings.HasPrefix(subject, native.NoticePrefix):
			stream = bus.Stream
			if !slices.ContainsFunc(captures[stream], func(capture string) bool { return bus.SubjectContains(capture, subject) }) {
				in.CatchupStreamSubjects[stream] = append(in.CatchupStreamSubjects[stream], subject)
			}
		}
		if _, ok := targets[stream]; !ok {
			return Inputs{}, fmt.Errorf("natslayout: catch-up's storage grant permits %s, which names no catch-up store", subject)
		}
		in.CatchupStorageCalls = append(in.CatchupStorageCalls, CatchupStorageCall{
			Call: subject, Target: stream, Response: topology.ResponseSingleton,
		})
	}
	return in, checkCatchupStorage(in)
}

func catchupTargets() map[string]string {
	targets := map[string]string{}
	for _, stream := range []string{
		native.MailboxStream, bus.Stream, kvStream + native.ContextRecordsBucket,
		kvStream + native.TransfersBucket, kvStream + topology.SessionRecordsBucket,
		kvStream + native.FanoutBucket, kvStream + native.MarksBucket,
		kvStream + bus.PrivateProjectsBucket, kvStream + native.PresenceBucket,
		topology.ControlStream,
	} {
		targets[stream] = stream
	}
	return targets
}

func catchupStores() []string {
	return []string{kvStream + native.TransfersBucket, kvStream + topology.SessionRecordsBucket}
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
		if _, ok := targets[stream]; !ok || strings.HasPrefix(stream, kvStream) {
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
			return fmt.Errorf("natslayout: the catch-up storage call %s targets %q, which is none of catch-up's stores", c.Call, c.Target)
		case c.Response != topology.ResponseSingleton && c.Response != topology.ResponseStream:
			return fmt.Errorf("natslayout: the catch-up storage call %s of %s names no response type", c.Call, c.Target)
		}
		if get := jsAPI + "DIRECT.GET." + topology.ControlStream; natsgrant.SubjectsOverlap(c.Call, get) || natsgrant.SubjectsOverlap(c.Call, get+".>") {
			return fmt.Errorf("natslayout: the catch-up storage call %s of %s is a direct get of %s", c.Call, c.Target, topology.ControlStream)
		}
		if strings.HasPrefix(c.Call, jsAPI) || strings.HasPrefix(c.Call, jsAck) {
			if stream, _ := jsNames(c.Call); stream != target {
				return fmt.Errorf("natslayout: the catch-up storage call %s does not name its target %s", c.Call, c.Target)
			}
			continue
		}
		if !slices.ContainsFunc(captures[target], func(capture string) bool { return bus.SubjectContains(capture, c.Call) }) {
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
