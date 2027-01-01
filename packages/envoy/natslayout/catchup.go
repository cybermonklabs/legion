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

func catchupStorageInputs(publish []string) (Inputs, error) {
	in := Inputs{
		CatchupStorageCalls:   make([]CatchupStorageCall, 0, len(publish)),
		CatchupStreamSubjects: map[string][]string{},
	}
	captures := declaredCaptures(Inputs{})
	families := writerFamilies()
	targets := catchupTargets()
	for _, subject := range publish {
		response, err := catchupResponseType(subject)
		if err != nil {
			return Inputs{}, err
		}
		stream, _ := jsNames(subject)
		if !strings.HasPrefix(subject, jsSubjects) {
			if i := slices.IndexFunc(families, func(f writerFamily) bool { return natsgrant.SubjectsOverlap(f.subject, subject) }); i >= 0 {
				return Inputs{}, fmt.Errorf("natslayout: catch-up's storage grant permits %s, which reaches %s of %s, and %s alone writes that", subject, families[i].subject, families[i].stream, families[i].account)
			}
			if stream, err = capturingStream(captures, subject); err != nil {
				return Inputs{}, err
			}
			if stream == "" && strings.HasPrefix(subject, bus.NotificationTopicPrefix) {
				stream = bus.Stream
				in.CatchupStreamSubjects[stream] = append(in.CatchupStreamSubjects[stream], subject)
			}
		}
		if _, ok := targets[stream]; !ok {
			return Inputs{}, fmt.Errorf("natslayout: catch-up's storage grant permits %s, which names no catch-up store", subject)
		}
		in.CatchupStorageCalls = append(in.CatchupStorageCalls, CatchupStorageCall{Call: subject, Target: stream, Response: response})
	}
	return in, checkCatchupStorage(in)
}

func catchupResponseType(call string) (ResponseType, error) {
	operation := strings.TrimPrefix(call, jsAPI)
	switch {
	case strings.HasPrefix(operation, "CONSUMER.INFO."), strings.HasPrefix(operation, "CONSUMER.RESET."), strings.HasPrefix(operation, "CONSUMER.LEADER.STEPDOWN."):
		return ResponseSingleton, nil
	case !strings.HasPrefix(call, jsSubjects):
		return ResponseSingleton, nil
	case strings.HasPrefix(operation, "CONSUMER.MSG.NEXT."):
		return ResponseStream, nil
	case strings.HasPrefix(operation, "STREAM.INFO."), strings.HasPrefix(operation, "STREAM.MSG.GET."):
		return ResponseSingleton, nil
	case strings.HasPrefix(operation, "DIRECT.GET.") && strings.Count(operation, ".") > 2:
		return ResponseSingleton, nil
	}
	return 0, fmt.Errorf("natslayout: catch-up's storage grant permits %s, and the layout does not know whether it answers once or more", call)
}

func capturingStream(captures map[string][]string, subject string) (string, error) {
	streams := slices.Sorted(maps.Keys(captures))
	for _, stream := range streams {
		if slices.ContainsFunc(captures[stream], func(capture string) bool { return bus.SubjectContains(capture, subject) }) {
			return stream, nil
		}
	}
	for _, stream := range streams {
		if i := slices.IndexFunc(captures[stream], func(capture string) bool { return natsgrant.SubjectsOverlap(capture, subject) }); i >= 0 {
			return "", fmt.Errorf("natslayout: catch-up's storage grant permits %s, which %s's capture %s holds only in part", subject, stream, captures[stream][i])
		}
	}
	return "", nil
}

func catchupTargets() map[string]string {
	targets := map[string]string{}
	for _, stream := range []string{
		native.MailboxStream, bus.Stream,
		kvStream + native.TransfersBucket, kvStream + topology.SessionRecordsBucket,
		kvStream + native.FanoutBucket,
		kvStream + bus.PrivateProjectsBucket, kvStream + native.PresenceBucket,
		topology.ControlStream,
	} {
		targets[stream] = stream
	}
	return targets
}

func catchupStores() []string {
	return []string{kvStream + topology.SessionRecordsBucket}
}

func readsTransfers(call string) bool {
	get := jsAPI + "DIRECT.GET." + kvStream + native.TransfersBucket
	return slices.ContainsFunc(append(natsgrant.TransferReads(), get, get+".>"), func(read string) bool { return bus.SubjectContains(read, call) })
}

func declaredCaptures(in Inputs) map[string][]string {
	captures := map[string][]string{}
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
		case c.Response != ResponseSingleton && c.Response != ResponseStream:
			return fmt.Errorf("natslayout: the catch-up storage call %s of %s names no response type", c.Call, c.Target)
		}
		if get := jsAPI + "DIRECT.GET." + topology.ControlStream; natsgrant.SubjectsOverlap(c.Call, get) || natsgrant.SubjectsOverlap(c.Call, get+".>") {
			return fmt.Errorf("natslayout: the catch-up storage call %s of %s is a direct get of %s", c.Call, c.Target, topology.ControlStream)
		}
		if target == kvStream+native.TransfersBucket && !readsTransfers(c.Call) {
			return fmt.Errorf("natslayout: the catch-up storage call %s is no read of %s, whose records the move tool alone writes", c.Call, c.Target)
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
	if c.Response == ResponseStream {
		return streamedResponse
	}
	return Response{}
}
