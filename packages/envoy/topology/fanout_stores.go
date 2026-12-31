package topology

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	fanoutOwner  = "dispatch://INFRA-8633"
	fanoutSource = "dispatch://INFRA-8633/artifact/fanout-way-a-draft-spec-txt"
)

const fanoutMaxBytes = 8704 << 20

const fanoutMaxMsgSize = len("NATS/1.0\r\n\r\n") + len("Nats-Expected-Last-Subject-Sequence: \r\n") + 20 +
	len("Nats-Expected-Last-Subject-Sequence-Subject: \r\n") + native.FanoutOwnerSubjectMaxBytes + native.FanoutBehindMaxBytes

const (
	fanoutLivenessAge      = 7 * time.Second
	fanoutLivenessMaxBytes = 1 << 20
)

func fanoutStream() *nats.StreamConfig {
	stream := bucketStream(&nats.KeyValueConfig{
		Bucket:       native.FanoutBucket,
		History:      1,
		MaxBytes:     fanoutMaxBytes,
		MaxValueSize: int32(fanoutMaxMsgSize),
		Storage:      nats.FileStorage,
		Replicas:     3,
	})
	stream.AllowRollup = false
	stream.AllowMsgTTL = true
	return &stream
}

func fanoutStores() []Store {
	var rows []Consumer
	for slice := range native.FanoutSlices {
		rows = append(rows, fanoutReader(FanoutRowsReaderName(slice), fanoutKeysOf("newest", slice), fanoutKeysOf("behind", slice)))
	}
	return []Store{
		{
			Stream:    fanoutStream(),
			Consumers: rows,
			Owner:     fanoutOwner,
			Source:    fanoutSource + `, "Rows, places and marks" and "The service shell", "Readers"; dispatch://INFRA-8535/comment/99ebd0cc-0537-433f-93dc-be71e9549a4f for the refused roll-ups, deny_delete and deny_purge; the byte limit holds its keys at ten times, as INFRA-7052's row of fan-out's stores counts them`,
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

// FanoutRowsReaderName is the durable name of slice's reader of its own rows and behind marks in
// native.FanoutBucket.
func FanoutRowsReaderName(slice int) string { return "fanout-rows-" + strconv.Itoa(slice) }

// FanoutLogReaderName is the durable name of slice's reader of the log.
func FanoutLogReaderName(slice int) string { return "fanout-log-" + strconv.Itoa(slice) }

// FanoutOldLogReaderName is the durable name of slice's reader of the old log, which serves the
// sessions that are behind.
func FanoutOldLogReaderName(slice int) string { return "fanout-oldlog-" + strconv.Itoa(slice) }

// FixedReader is a durable consumer that provisioning makes by its name.
type FixedReader = OwnerReader

// FanoutLogReaders declares the log reader and the old-log reader of each of fan-out's slices, each a
// fixed reader of the whole log. The log's row is not fan-out's, so Declared does not hold them:
// whoever makes readers on the log makes these by their exact names, and fan-out alone sets them back
// and pulls from them. Like each reader of fan-out's rows, which the row of native.FanoutBucket holds,
// each confirms nothing and starts at its stream's first number, since CONSUMER.RESET sets a reader
// back to a number that it names only under that deliver policy.
func FanoutLogReaders() []OwnerReader {
	var readers []OwnerReader
	for slice := range native.FanoutSlices {
		for _, name := range []string{FanoutLogReaderName(slice), FanoutOldLogReaderName(slice)} {
			readers = append(readers, OwnerReader{Stream: consumernames.NotificationStream, Consumer: fanoutReader(name)})
		}
	}
	return readers
}

// IsFanoutLogReader reports whether durable is the name of one of FanoutLogReaders.
func IsFanoutLogReader(durable string) bool {
	for slice := range native.FanoutSlices {
		if durable == FanoutLogReaderName(slice) || durable == FanoutOldLogReaderName(slice) {
			return true
		}
	}
	return false
}

// ParseMarkOwners reads value, the stack's ENVOY_MARK_OWNERS: owners separated by commas, where the
// empty value names none. It refuses an owner that Readers refuses, a malformed or repeated one, and
// returns the owners sorted, so that one set of owners always gives one list.
func ParseMarkOwners(value string) ([]string, error) {
	if value == "" {
		return nil, nil
	}
	owners := strings.Split(value, ",")
	if _, err := fanoutOwnerReaders(owners); err != nil {
		return nil, err
	}
	slices.Sort(owners)
	return owners, nil
}

// FixedReaders is Readers(owners) without the consumers of Declared's rows, which the apply of those
// rows makes: the sixteen log readers and each owner's mail reader.
func FixedReaders(owners []string) ([]OwnerReader, error) {
	readers, err := fanoutOwnerReaders(owners)
	if err != nil {
		return nil, err
	}
	return append(FanoutLogReaders(), readers...), nil
}

// Readers joins each declared store's consumers with the fixed log readers and the owners' mail readers.
func Readers(owners []string) ([]OwnerReader, error) {
	fixed, err := FixedReaders(owners)
	if err != nil {
		return nil, err
	}
	var joined []OwnerReader
	for _, store := range Declared() {
		for _, consumer := range store.Consumers {
			joined = append(joined, OwnerReader{Stream: store.Name(), Consumer: consumer})
		}
	}
	return append(joined, fixed...), nil
}

// FanoutReads reports whether reader, one of Readers, is fan-out's own: a reader of its rows or of the
// log, which fan-out alone sets back and pulls from.
func FanoutReads(reader OwnerReader) bool { return reader.Consumer.Owner == fanoutOwner }

// MailOwner names the owner of reader, one of Readers, where it is that owner's reader of its mail in
// native.FanoutBucket, and reports false for every other reader.
func MailOwner(reader OwnerReader) (string, bool) {
	if reader.Stream != "KV_"+native.FanoutBucket || FanoutReads(reader) {
		return "", false
	}
	return strings.CutPrefix(reader.Consumer.Config.Durable, OwnerReaderName(""))
}

func fanoutOwnerReaders(owners []string) ([]OwnerReader, error) {
	var readers []OwnerReader
	for i, owner := range owners {
		if slices.Contains(owners[:i], owner) {
			return nil, fmt.Errorf("topology: owner %q is named twice", owner)
		}
		declared, err := OwnerReaders("", owner)
		if err != nil {
			return nil, err
		}
		for _, reader := range declared {
			if reader.Stream == "KV_"+native.FanoutBucket {
				readers = append(readers, reader)
			}
		}
	}
	return readers, nil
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
		Source: fanoutSource + `, "The start of a slice", "The old-log reader" and "The service shell", "Readers"`,
	}
}
