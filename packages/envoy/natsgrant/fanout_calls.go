package natsgrant

import (
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The calls on a store and on a reader of fan-out, each with a placeholder for the name it takes:
// every call at which nats-server changes the stream or the consumer, or gives out one of the
// consumer's messages. The reads (INFO, LIST, NAMES, STREAM.MSG.GET and STREAM.SNAPSHOT) and
// LEADER.STEPDOWN are no such call, and nats-server answers its calls under ACCOUNT, SERVER and META
// in the system account alone. A create that names only the stream counts for each of the stream's
// readers, since its body can name one.
var (
	fanoutStoreForms = []string{
		kvSubjects + "<bucket>.>",
		jsAPI + "STREAM.CREATE.KV_<bucket>",
		jsAPI + "STREAM.UPDATE.KV_<bucket>",
		jsAPI + "STREAM.DELETE.KV_<bucket>",
		jsAPI + "STREAM.PURGE.KV_<bucket>",
		jsAPI + "STREAM.MSG.DELETE.KV_<bucket>",
		jsAPI + "STREAM.RESTORE.KV_<bucket>",
		"$JS.SNAPSHOT.RESTORE.KV_<bucket>.*",
		jsAPI + "STREAM.CANCEL_MOVE.KV_<bucket>",
		jsAPI + "STREAM.PEER.REMOVE.KV_<bucket>",
		jsAPI + "STREAM.PEER.EVACUATE.KV_<bucket>",
	}
	fanoutReaderForms = []string{
		jsAPI + "CONSUMER.CREATE.<stream>",
		jsAPI + "CONSUMER.CREATE.<stream>.<reader>",
		jsAPI + "CONSUMER.CREATE.<stream>.<reader>.>",
		jsAPI + "CONSUMER.DURABLE.CREATE.<stream>.<reader>",
		jsAPI + "CONSUMER.DELETE.<stream>.<reader>",
		jsAPI + "CONSUMER.PAUSE.<stream>.<reader>",
		jsAPI + "CONSUMER.RESET.<stream>.<reader>",
		jsAPI + "CONSUMER.UNPIN.<stream>.<reader>",
		jsAPI + "CONSUMER.PEER.REMOVE.<stream>.<reader>",
		jsAPI + "CONSUMER.PEER.EVACUATE.<stream>.<reader>",
		jsAPI + "CONSUMER.MSG.NEXT.<stream>.<reader>",
		jsAck + "<stream>.<reader>.>",
		jsAck + "_.*.<stream>.<reader>.>",
	}
)

// FanoutCall is one call that changes what fan-out keeps, or takes a message from one of its readers.
// On is the store, by its bucket, or the reader, as <stream>.<reader>. Form is the call with a
// placeholder for On, and Subject the pattern of the subjects it is published on.
type FanoutCall struct{ On, Form, Subject string }

// FanoutCalls are the calls on each of fan-out's two stores and 24 readers, all of one before the next.
func FanoutCalls() []FanoutCall { return slices.Clone(fanoutCalls()) }

var fanoutCalls = sync.OnceValue(func() []FanoutCall {
	var calls []FanoutCall
	add := func(on string, forms []string, names ...string) {
		fill := strings.NewReplacer(names...)
		for _, form := range forms {
			calls = append(calls, FanoutCall{On: on, Form: form, Subject: fill.Replace(form)})
		}
	}
	for _, bucket := range []string{native.FanoutBucket, topology.FanoutLivenessBucket} {
		add(bucket, fanoutStoreForms, "<bucket>", bucket)
	}
	for _, reader := range fanoutReaders() {
		stream, durable := reader.Stream, reader.Consumer.Config.Durable
		add(stream+"."+durable, fanoutReaderForms, "<stream>", stream, "<reader>", durable)
	}
	return calls
})

// FanoutCallsOf are the calls of FanoutCalls that p has a right to: those with a subject in p's
// publish allow and outside its publish deny. An empty allow admits every subject.
func FanoutCallsOf(p Permissions) []FanoutCall {
	return slices.DeleteFunc(FanoutCalls(), func(call FanoutCall) bool {
		reached := len(p.Publish) == 0 || slices.ContainsFunc(p.Publish, func(allow string) bool { return SubjectsOverlap(allow, call.Subject) })
		return !reached || PassesFamily(p, call.Subject)
	})
}
