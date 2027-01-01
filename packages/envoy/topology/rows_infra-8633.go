package topology

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	fanoutState    = FanoutStateBucket
	fanoutLiveness = FanoutLivenessBucket
)

const fanoutLivenessTTL = 7 * time.Second

const fanoutProcesses = 1_000

type fanoutValue struct {
	bytes  int
	source string
}

const fanoutHeaderCounted = "since nats-server v2.15.4 counts a message's header block against max_msg_size (INFRA-8633's architect, Envoy 2026-12-24: f21c7397)"

var fanoutSeqMax = strconv.FormatUint(math.MaxUint64, 10)

func fanoutHeaderBytes(lines []string) int {
	if len(lines) == 0 {
		return 0
	}
	n := len("NATS/1.0\r\n") + len("\r\n")
	for _, line := range lines {
		n += len(line) + len("\r\n")
	}
	return n
}

func fanoutRecord(subject string, subjectBytes int, header []string, value fanoutValue) Number {
	names := make([]string, len(header))
	for i, line := range header {
		names[i], _, _ = strings.Cut(line, ":")
	}
	headerBytes := fanoutHeaderBytes(header)
	return Number{
		Value: strconv.Itoa(StoredRecordBytes(subjectBytes, headerBytes, value.bytes)),
		Source: fmt.Sprintf("one record in nats-server 2.15.3's file store (StoredRecordBytes): the subject `%s`, at most %d B; a header block of %d B (%s); and a value of %d B, %s",
			subject, subjectBytes, headerBytes, strings.Join(names, ", "), value.bytes, value.source),
	}
}

// fanoutForm is one form of a record in fan-out's bucket: its key's subject, the header block and the
// value of its largest write, and its keys at ten times.
type fanoutForm struct {
	what, subject string
	subjectBytes  int
	header        []string
	value         fanoutValue
	count         Number
}

func fanoutMaximum(constant string, bytes int) fanoutValue {
	return fanoutValue{bytes: bytes, source: "native." + constant + ", generated beside the form's codec, which refuses a longer one"}
}

func fanoutForms() []fanoutForm {
	subject := func(key string) string { return "$KV." + fanoutState + "." + key }
	revision := []string{"Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax}
	expiring := append(slices.Clone(revision), fmt.Sprintf("Nats-TTL: %dh", 2*notificationRetention/time.Hour))
	owned := append(slices.Clone(revision), "Nats-Expected-Last-Subject-Sequence-Subject: "+subject("owner."+strconv.Itoa(native.FanoutSlices-1)))
	const load = "dispatch://INFRA-8633/spec, R3, at tenfold load with room: "
	perSlice := Number{Value: strconv.Itoa(native.FanoutSlices), Source: "native.FanoutSlices: one key for each slice, whatever the load"}
	return []fanoutForm{
		{"sessions' newest values `newest.<slice>.<session>`", subject("newest.<slice>.<session>"), native.FanoutRowSubjectMaxBytes, expiring,
			fanoutMaximum("FanoutRowMaxBytes", native.FanoutRowMaxBytes), Number{Value: "170440", Source: load + "the rows"}},
		{"behind marks and their end markers `behind.<slice>.<session>`", subject("behind.<slice>.<session>"), native.FanoutBehindSubjectMaxBytes, owned,
			fanoutMaximum("FanoutBehindMaxBytes", native.FanoutBehindMaxBytes), Number{Value: "85220", Source: load + "the marks and end markers together, since an end marker replaces its mark and is the smaller record"}},
		{"slices' places `place.<slice>`", subject("place.<slice>"), native.FanoutPlaceSubjectMaxBytes, owned,
			fanoutMaximum("FanoutPlaceMaxBytes", native.FanoutPlaceMaxBytes), perSlice},
		{"slices' owners `owner.<slice>`", subject("owner.<slice>"), native.FanoutOwnerSubjectMaxBytes, revision,
			fanoutMaximum("FanoutOwnerMaxBytes", native.FanoutOwnerMaxBytes), perSlice},
		{"signs of a fault `sign.<slice>`", subject("sign.<slice>"), native.FanoutSignSubjectMaxBytes, owned,
			fanoutMaximum("FanoutSignMaxBytes", native.FanoutSignMaxBytes), perSlice},
		{"loss values `loss.<store>`", subject("loss.<store>"), native.FanoutLossSubjectMaxBytes, revision,
			fanoutMaximum("FanoutLossMaxBytes", native.FanoutLossMaxBytes), Number{Value: "2", Source: "native.FanoutLossStoreLog and native.FanoutLossStoreMailboxes: one key for each store"}},
	}
}

func fanoutStateTerms() []Term {
	var terms []Term
	for _, form := range fanoutForms() {
		terms = append(terms, Term{
			What:    form.what,
			Size:    fanoutRecord(form.subject, form.subjectBytes, form.header, form.value),
			Count:   &form.count,
			History: oneRecordPerKey(),
		})
	}
	return terms
}

func fanoutLivenessTerms() []Term {
	subject := "$KV." + fanoutLiveness + "."
	return []Term{
		{
			What: "liveness keys `<process>`",
			Size: fanoutRecord(subject+"<process>", len(subject)+native.FanoutProcessMaxBytes,
				[]string{"Nats-Expected-Last-Subject-Sequence: " + fanoutSeqMax, "KV-Operation: DEL"},
				fanoutMaximum("FanoutOwnerMaxBytes", native.FanoutOwnerMaxBytes)),
			Count:   &Number{Value: strconv.Itoa(fanoutProcesses), Source: fanoutDesign + ", \"Ownership and liveness\": one key for each process that wrote in the last " + fanoutLivenessTTL.String() + ", counted as " + strconv.Itoa(fanoutProcesses) + " processes, far more than the " + strconv.Itoa(native.FanoutSlices) + " slices can use"},
			History: oneRecordPerKey(),
		},
	}
}

const fanoutSizingSource = "dispatch://INFRA-7052/spec#b-storage-bytes (R1): each term's largest record × its keys at ten times, ÷ 0.5, rounded up to a MiB, and no less than the 64 MiB floor"

func fanoutStateRow() Store {
	largest := 0
	for _, form := range fanoutForms() {
		largest = max(largest, fanoutHeaderBytes(form.header)+form.value.bytes)
	}
	sizing := &Sizing{
		Terms:  fanoutStateTerms(),
		Source: "dispatch://INFRA-7052/artifact/fanout-capacity-conditional-20261229-md, over dispatch://INFRA-7052/spec#b-storage-bytes (R1): each form's largest record × its keys at ten times, ÷ 0.5, rounded up to a MiB",
	}
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:       fanoutState,
			History:      1,
			MaxValueSize: int32(largest + RequestInfoHeaderMaxBytes),
			MaxBytes:     Store{Sizing: sizing}.StatedLimit(),
			Storage:      nats.FileStorage,
			Replicas:     Replicas,
		},
		Consumers:   fanoutRowsReaders(),
		AllowMsgTTL: true,
		NoRollup:    true,
		Owner:       "INFRA-8633",
		Writer:      "fan-out, with its operator's sign command",
		WriteRule:   "newest.<slice>.<session>, behind.<slice>.<session>, place.<slice>, owner.<slice>, sign.<slice> and loss.<store>, each a write of its own conditional on a revision; a newest value ends 144 hours after its last write, and an ended behind mark is a delete marker with a 1-hour Nats-TTL",
		BackedUp:    true,
		Source:      "dispatch://INFRA-7052/spec, \"Work that stays with other owners\", fan-out's own rows: one value for each key, no age, per-message TTLs, no roll-up, no atomic batch, backed up; max_value_size the largest header block and value of one write (fanoutForms) and the header its import adds (RequestInfoHeaderMaxBytes), " + fanoutHeaderCounted,
		Sizing:      sizing,
		Subjects:    &Number{Value: ceil(sizing.totals().messages).String(), Source: "dispatch://INFRA-7052/spec#b-storage-memory (R2): one subject for each key that its Sizing counts"},
	}
}

func rowsINFRA8633() []Store {
	return []Store{
		fanoutStateRow(),
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   fanoutLiveness,
				History:  1,
				TTL:      fanoutLivenessTTL,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-8633",
			Writer:    "fan-out's processes",
			WriteRule: "one key for each process, <process>, written every 2 seconds and gone " + fanoutLivenessTTL.String() + " after its last write",
			Source:    fanoutDesign + ", \"Ownership and liveness\": a write every 2 seconds and an age of 7; not backed up; the byte limit is Sizing's floor",
			Sizing:    &Sizing{Terms: fanoutLivenessTerms(), Source: fanoutSizingSource},
		},
	}
}
