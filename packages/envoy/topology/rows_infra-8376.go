package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	ciEvidenceBudget      = `dispatch://INFRA-8376/artifact/plan-md@v32, D16, "Finite byte budget"`
	ciEvidenceMeasurement = "dispatch://INFRA-8727/comment/a9667847-694d-4bbc-859f-178eeb7b94b1 and dispatch://INFRA-8376/artifact/step6-measurements-md@v3"
)

const (
	ciEvidenceHeads         = 107_851
	ciEvidenceRevisionBytes = 13_905
)

const (
	ciEvidenceSourceMetadataBytes = 4 << 10
	ciEvidenceSentBytes           = 8 << 10
	ciEvidenceReceiptBytes        = 4 << 10
	ciEvidenceControlBytes        = 64 << 10
)

const ciEvidenceMaxBytes = 198_676 << 20

func ciEvidenceSizing() *Sizing {
	heads := func(rule string) string {
		return ciEvidenceBudget + ": " + rule + ", at ten times; N = 107,851 heads, 87,691 retained heads and 120 unknown heads an hour × 168 hours (" + ciEvidenceMeasurement + ")"
	}
	return &Sizing{
		Terms: []Term{
			{
				What: "payload envelopes, each two kept revision texts and the source metadata",
				Size: Number{
					Value:  strconv.Itoa(2*ciEvidenceRevisionBytes + ciEvidenceSourceMetadataBytes),
					Source: ciEvidenceBudget + ": an envelope holds two compressed revision texts of s bytes and its source metadata, at most 4 KiB with its key and stored-message overhead, 2s + 4,096; s = 13,905 = max(13,312, (n × U + (N − n) × H) / N), 13,904.60 rounded up to a whole byte, with n = 14,238, U = 3,914.74 and H = 15,424 (" + ciEvidenceMeasurement + ")",
				},
				Count:   &Number{Value: strconv.Itoa(10 * 2 * ciEvidenceHeads), Source: heads("P = 2N payload envelopes, for the seven-day population and the extra physical-backstop day without assuming uniform arrivals")},
				History: oneRecordPerKey(),
			},
			{
				What:    "sending-state values",
				Size:    Number{Value: strconv.Itoa(ciEvidenceSentBytes), Source: ciEvidenceBudget + ": each sent value at most 8 KiB, its key and stored-message overhead included"},
				Count:   &Number{Value: strconv.Itoa(10 * 3 * ciEvidenceHeads), Source: heads("A = 3N sending-state values, for their possible lifetime across a source series and its physical backstop")},
				History: oneRecordPerKey(),
			},
			{
				What:    "expiry receipts",
				Size:    Number{Value: strconv.Itoa(ciEvidenceReceiptBytes), Source: ciEvidenceBudget + ": each receipt at most 4 KiB, its key and stored-message overhead included"},
				Count:   &Number{Value: strconv.Itoa(10 * 2 * ciEvidenceHeads), Source: heads("X = 2N small expiry receipts for eight days, covering two seven-day population windows")},
				History: oneRecordPerKey(),
			},
			{
				What:    "the three fixed control keys",
				Size:    Number{Value: strconv.Itoa(ciEvidenceControlBytes), Source: ciEvidenceBudget + ": three fixed control keys receive another 64 KiB, together"},
				Count:   &Number{Value: "10", Source: ciEvidenceBudget + ": B multiplies its whole bracket by ten, the control keys' 64 KiB among it, a budget of ten times 64 KiB rather than a count of keys"},
				History: oneRecordPerKey(),
			},
		},
		Source: ciEvidenceBudget + ", B's bracket at ten times, P × (2s + 4,096) + A × 8,192 + X × 4,096 + 65,536 with P = 2N, A = 3N, X = 2N (" + ciEvidenceMeasurement + "): the byte limit is the terms' sum ÷ 0.5, rounded up to a MiB, so that ten times the stock fills at most half of it (dispatch://INFRA-7052/spec#b-storage-bytes, R1), in place of the budget's ÷ 0.7, 148,805,517,312 bytes",
	}
}

func rowsINFRA8376() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:       CIEvidenceBucket,
				History:      1,
				TTL:          192 * time.Hour,
				MaxValueSize: 960 << 10,
				MaxBytes:     ciEvidenceMaxBytes,
				Storage:      nats.FileStorage,
				Replicas:     Replicas,
			},
			Owner:     "INFRA-8376",
			Writer:    "the webhook listener's fold, and Dispatch's CI writer until dispatch://INFRA-6722 stops it; the topology apply makes the bucket",
			WriteRule: "for each pull request head, its source series under head.<owner>.<repository>.<sha>.src.<series>, its evidence and kept revision text, left as a small expiry receipt once the series expires, and its sending state under head.<owner>.<repository>.<sha>.sent; and three fixed control keys. Each write is fenced by head: one publish that expects the last sequence of $KV.envoy_ci_evidence.head.<owner>.<repository>.<sha>.>, never a plain put, create, update, delete or purge. The 192-hour age, a day past the seven-day source deadline, removes what is left",
			BackedUp:  true,
			Source:    ciEvidenceBudget + ", its table of settings, as dispatch://INFRA-7052/comment/4bd08a8e-6428-4945-a243-702f516b894f carries them into this table: history 1, a 192-hour age, a stored value of at most 960 KiB, discard new and no subject delete-marker TTL; the byte limit is Sizing's; the backup takes it, dispatch://INFRA-7052/comment/8d8231ae-b2e5-4ea0-bc9b-61e48de75bb2",
			Sizing:    ciEvidenceSizing(),
		},
	}
}
