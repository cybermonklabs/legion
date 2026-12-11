package testnats

import (
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
)

// CIRevisionsInterim is intake's CI evidence revisions stream (cievidence.RevisionsStream) and
// Dispatch's durable on it (cievidence.DispatchDurable) with the values that topology.Declared() of
// github.com/sjawhar/envoy/topology, the one source of their settings, declares. It exists only
// while that package is absent from this module: once it is present, its callers take
// topology.Declared() and this fixture goes.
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
