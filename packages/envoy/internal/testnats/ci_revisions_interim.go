package testnats

import (
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
)

// CIRevisionsInterim is intake's CI evidence revisions stream (cievidence.RevisionsStream) and
// Dispatch's durable on it (cievidence.DispatchDurable) with the values that topology.Declared() of
// github.com/sjawhar/envoy/topology, the one source of their settings, declares. It exists only
// while that package is absent from this base: the change that merges second, this fixture's or
// that package's, replaces its callers with topology.Declared() and deletes it.
//
// The stream takes every head's subject and keeps a revision until each of its consumers
// acknowledges it (interest retention), on file. When full it refuses a publication rather than
// drop a stored revision (DiscardNew); it ages nothing out, has a two-minute duplicate window and
// a finite byte limit. The durable reads every head's subject from the stream's start, takes an
// explicit acknowledgement of each revision, waits two minutes for it and has no redelivery limit.
// Replicas are 1, all a test's one server holds.
func CIRevisionsInterim() (natsgo.StreamConfig, natsgo.ConsumerConfig) {
	return natsgo.StreamConfig{
		Name:       cievidence.RevisionsStream,
		Subjects:   []string{cievidence.RevisionsSubjects},
		Retention:  natsgo.InterestPolicy,
		Storage:    natsgo.FileStorage,
		Discard:    natsgo.DiscardNew,
		MaxAge:     0,
		Duplicates: 2 * time.Minute,
		MaxBytes:   64 << 20,
		Replicas:   1,
	}, natsgo.ConsumerConfig{
		Durable:       cievidence.DispatchDurable,
		AckPolicy:     natsgo.AckExplicitPolicy,
		DeliverPolicy: natsgo.DeliverAllPolicy,
		FilterSubject: cievidence.RevisionsSubjects,
		AckWait:       2 * time.Minute,
	}
}
