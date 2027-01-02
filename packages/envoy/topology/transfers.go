package topology

import (
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const kvUpdateHeader = len("NATS/1.0\r\n") + len("Nats-Expected-Last-Subject-Sequence: ") + 20 + len("\r\n\r\n")

const (
	transferMaxBytes  = 96 << 10
	transfersMaxBytes = 1 << 30
	transfersSource   = "dispatch://INFRA-8537/comment/1452e4e5-7bd7-44e9-85e2-8d2fdcfb2c11"
)

func transfers() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:       native.TransfersBucket,
			History:      1,
			MaxValueSize: int32(transferMaxBytes + kvUpdateHeader + RequestInfoHeaderMaxBytes),
			MaxBytes:     transfersMaxBytes,
			Storage:      nats.FileStorage,
			Replicas:     3,
		},
		Source: transfersSource + ": history 1, no age, three copies on file, no atomic batch and a byte limit of 1 GiB; a record is at most 96 KiB (dispatch://INFRA-8537/comment/2ef3dd16-d1bc-4204-b68f-356772fbd3a3), and max_value_size adds kv Update's " + strconv.Itoa(kvUpdateHeader) + "-byte expected-sequence header (kvUpdateHeader) and the header its import adds (RequestInfoHeaderMaxBytes)",
	}
}
