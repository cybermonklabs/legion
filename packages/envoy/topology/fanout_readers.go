package topology

import (
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const fanoutDesign = "dispatch://INFRA-8633/artifact/design-md"

func fanoutRowsReaders() []Consumer {
	var readers []Consumer
	for slice := range native.FanoutSlices {
		readers = append(readers, fanoutReader(FanoutRowsReaderName(slice), fanoutKeysOf("newest", slice), fanoutKeysOf("behind", slice)))
	}
	return readers
}

func fanoutLogReaders() []Consumer {
	var readers []Consumer
	for slice := range native.FanoutSlices {
		readers = append(readers, fanoutReader(FanoutLogReaderName(slice)), fanoutReader(FanoutOldLogReaderName(slice)))
	}
	return readers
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

// FanoutReaders is every reader that fan-out alone uses: the readers of its rows' store, and the log
// reader and the old-log reader of each slice. Each delivers from the first number, since
// CONSUMER.RESET takes a number under that deliver policy alone.
func FanoutReaders() []FixedReader {
	return append(readersOf("KV_"+FanoutStateBucket, fanoutRowsReaders()), FanoutLogReaders()...)
}

// FanoutLogReaders is the log reader and the old-log reader of each slice.
func FanoutLogReaders() []FixedReader { return readersOf(Stream, fanoutLogReaders()) }

func readersOf(stream string, consumers []Consumer) []FixedReader {
	var readers []FixedReader
	for _, consumer := range consumers {
		readers = append(readers, FixedReader{Stream: stream, Consumer: consumer})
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
		Owner:  "INFRA-8633",
		Source: fanoutDesign + `, "The start of a slice", "The old-log reader" and "Readers"`,
	}
}
