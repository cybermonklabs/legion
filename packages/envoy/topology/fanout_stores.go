package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	fanoutOwner  = "dispatch://INFRA-8633"
	fanoutSource = "dispatch://INFRA-8633/artifact/design-md"
)

const fanoutMaxBytes = 16_558 << 20

const fanoutMaxMsgSize = len("NATS/1.0\r\n\r\n") + len("Nats-Expected-Last-Subject-Sequence: \r\n") + 20 +
	len("Nats-Expected-Last-Subject-Sequence-Subject: \r\n") + native.FanoutOwnerSubjectMaxBytes +
	RequestInfoHeaderMaxBytes + native.FanoutBehindMaxBytes

const (
	fanoutLivenessAge      = 7 * time.Second
	fanoutLivenessMaxBytes = 1 << 20
)

func fanoutStores() []Store {
	state := bucketStream(&nats.KeyValueConfig{
		Bucket:       native.FanoutBucket,
		History:      1,
		MaxBytes:     fanoutMaxBytes,
		MaxValueSize: int32(fanoutMaxMsgSize),
		Storage:      nats.FileStorage,
		Replicas:     3,
	})
	state.AllowRollup = false
	state.AllowMsgTTL = true
	var rows []Consumer
	for slice := range native.FanoutSlices {
		rows = append(rows, fanoutReader(FanoutRowsReaderName(slice), fanoutKeysOf("newest", slice), fanoutKeysOf("behind", slice)))
	}
	return []Store{
		{
			Stream:    &state,
			Consumers: rows,
			Owner:     fanoutOwner,
			Source:    fanoutSource + `, "Rows, places and behind marks" and "Readers"; the byte limit is twice what its keys take at ten times, each at its largest, by dispatch://INFRA-7052/artifact/fanout-capacity-conditional-20261229-md without the keys of the marks of suspended sessions`,
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   FanoutLivenessBucket,
				History:  1,
				TTL:      fanoutLivenessAge,
				MaxBytes: fanoutLivenessMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  fanoutOwner,
			Source: fanoutSource + `, "Ownership and liveness": a write every 2 seconds and an age of 7`,
		},
	}
}

func fanoutKeysOf(kind string, slice int) string {
	return "$KV." + native.FanoutBucket + "." + kind + "." + strconv.Itoa(slice) + ".>"
}

// FanoutRowsReaderName is the durable name of slice's reader of its rows and behind marks.
func FanoutRowsReaderName(slice int) string { return "fanout-rows-" + strconv.Itoa(slice) }

// FanoutLogReaderName is the durable name of slice's reader of the log.
func FanoutLogReaderName(slice int) string { return "fanout-log-" + strconv.Itoa(slice) }

// FanoutOldLogReaderName is the durable name of slice's reader of the old log, which serves the
// sessions that are behind.
func FanoutOldLogReaderName(slice int) string { return "fanout-oldlog-" + strconv.Itoa(slice) }

// FixedReader is a durable consumer that provisioning makes by its name.
type FixedReader struct {
	Stream   string
	Consumer Consumer
}

// FanoutLogReaders is the log reader and the old-log reader of each of fan-out's slices. Declared has
// no row for the log, so it does not hold them.
func FanoutLogReaders() []FixedReader {
	var readers []FixedReader
	for slice := range native.FanoutSlices {
		for _, name := range []string{FanoutLogReaderName(slice), FanoutOldLogReaderName(slice)} {
			readers = append(readers, FixedReader{Stream: consumernames.NotificationStream, Consumer: fanoutReader(name)})
		}
	}
	return readers
}

// FanoutReaders is every reader that fan-out alone uses: the readers of its rows' store and
// FanoutLogReaders. Each delivers from the first number, since CONSUMER.RESET takes a number under that
// deliver policy alone.
func FanoutReaders() []FixedReader { return append(readersOf(fanoutStores()), FanoutLogReaders()...) }

// FixedReaders is every consumer that provisioning makes: those of Declared's rows and
// FanoutLogReaders.
func FixedReaders() []FixedReader { return append(readersOf(Declared()), FanoutLogReaders()...) }

func readersOf(stores []Store) []FixedReader {
	var readers []FixedReader
	for _, store := range stores {
		for _, consumer := range store.Consumers {
			readers = append(readers, FixedReader{Stream: store.Name(), Consumer: consumer})
		}
	}
	return readers
}

func fanoutReader(name string, filters ...string) Consumer {
	return Consumer{
		Config: nats.ConsumerConfig{
			Durable:        name,
			DeliverPolicy:  nats.DeliverAllPolicy,
			AckPolicy:      nats.AckNonePolicy,
			ReplayPolicy:   nats.ReplayInstantPolicy,
			FilterSubjects: filters,
		},
		Owner:  fanoutOwner,
		Source: fanoutSource + `, "The start of a slice", "The old-log reader" and "Readers"`,
	}
}
