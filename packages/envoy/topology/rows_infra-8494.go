package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

var mergeStateReadAt = time.Date(2026, 12, 28, 22, 37, 0, 0, time.UTC)

const mergeStateReading = "production's hub, read 2026-12-28 22:37Z for KV_envoy_merge_state: "

// mergeStateRecords counts the bucket's records, which are its subjects too: it keeps one record
// of each key.
func mergeStateRecords() Number {
	return Number{
		Value:       "75060",
		Source:      mergeStateReading + "at most 7,506 records in the 7 days, the same over 30 days, at ten times",
		Query:       `max_over_time(nats_stream_total_messages{stream_name="KV_envoy_merge_state"}[7d])`,
		EvaluatedAt: mergeStateReadAt,
	}
}

func mergeStateSizing() *Sizing {
	records := mergeStateRecords()
	return &Sizing{
		Terms: []Term{{
			What: "merge-state records",
			Size: Number{
				Value:       "3508278/7506",
				Source:      mergeStateReading + "the bucket's 7-day maximum of 3,508,278 bytes, the same over 30 days, over its 7-day maximum of 7,506 records, so that the size times the count is that byte maximum; at the reading its three servers held 2,659,452 to 2,739,168 bytes in 5,045 to 5,262 records, about 527 bytes each",
				Query:       `max_over_time(nats_stream_total_bytes{stream_name="KV_envoy_merge_state"}[7d])`,
				EvaluatedAt: mergeStateReadAt,
			},
			Count:   &records,
			History: oneRecordPerKey(),
		}},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): ten times the bucket's largest measured size ÷ 0.5, rounded up to a MiB",
	}
}

func rowsINFRA8494() []Store {
	subjects := mergeStateRecords()
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   MergeStateBucket,
				History:  1,
				MaxBytes: 67 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Owner:     "INFRA-8494",
			Writer:    "the listener's merge-state reader (internal/mergestate)",
			WriteRule: "one record per pull request, merge.<owner>.<repo>.pr<number>.state, and per topic that names none, merge_topic.<owner>.<repo>.pr<number>.state, holding its owed reads and what each session was told; a purge of its key removes a merged pull request's record, one closed for 60 days and a topic's whose interest ended",
			Source:    "internal/mergestate/bound.go, Open: file storage, no age, and an age the hub holds set back to none; the byte limit is Sizing's, ⌈10 × 3,508,278 B ÷ 0.5⌉ = 70,165,560 B, so 67 MiB; not backed up, since the bucket fills itself again after a loss (dispatch://INFRA-9444/comment/f14b49aa-14a4-4748-815d-8aebd34e4823)",
			Subjects:  &subjects,
			Sizing:    mergeStateSizing(),
		},
	}
}
