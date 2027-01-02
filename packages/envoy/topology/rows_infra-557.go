package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

const keyedSizingSource = "dispatch://INFRA-7052/artifact/plan-md, s-limits step 2 (decision 48), over dispatch://INFRA-7052/spec#b-storage-bytes (R1): ten times a bound on every key the bucket keeps, times each key's largest record and its history depth, ÷ 0.5, rounded up to a MiB, and the 64 MiB floor where that is smaller"

const keyedRowsDecision = "dispatch://INFRA-7052/comment/c4e29965-8206-4afa-9679-7994672ba44f"

const listenerStateDecision = "dispatch://INFRA-6725/comment/62aaf842-7f7f-404a-93db-a2bb24f1034a (dispatch://INFRA-7052/artifact/plan-md@v126, decision 74 (2))"

// maxHostName is the longest host name that Linux takes.
const maxHostName = 64

// The largest record of each kind of mark whose machine id and instance are host names.
var (
	handBackMarkBytes = StoredRecordBytes(len("$KV."+ListenerStateBucket+".handback.listener-.")+maxHostName+20, 0, len(`{"instance":"","boot":"","revision":}`)+maxHostName+16+20)
	standbyMarkBytes  = StoredRecordBytes(len("$KV."+ListenerStateBucket+".standby.listener-.")+maxHostName+16, 0, len(`{"instance":"","boot":"","holder_boot":""}`)+maxHostName+16+16)
)

// listenerLedgerKeys is how many keys of the delivery ledger the bucket holds at ten times today's load.
func listenerLedgerKeys() *Number {
	return &Number{
		Value:       "84780",
		Source:      "ten times the 8,478 delivery outcomes that can write a ledger key, one key for each (internal/dedupe/kv.go), in the busiest 20 minutes, the bucket's age (ListenerStateMaxAge), of 35 days: an outcome skipped or dedupe writes none",
		Query:       `max_over_time(sum(increase(envoy_messages_delivered_total{delivery_status!~"skipped|dedupe"}[20m]))[35d:10m])`,
		EvaluatedAt: time.Date(2027, time.January, 1, 22, 16, 10, 0, time.UTC),
	}
}

func listenerStateSizing() *Sizing {
	const markNames = ", with a machine id and an instance of at most 64 bytes each, the longest host name, in nats-server's file store record (StoredRecordBytes)"
	return &Sizing{
		Terms: []Term{
			{
				What:    "leases",
				Size:    Number{Source: "not known yet (dispatch://INFRA-7052): the largest lease record (cmd/listener/lease_record.go), which names its pod's instance, ENVOY_INSTANCE_ID or the host name, at a length that no code bounds"},
				Count:   &Number{Source: "not known yet (dispatch://INFRA-7052): ten times the 7-day maximum of distinct machine ids in the session store, once each lease key is shown to be one of them (" + listenerStateDecision + ")"},
				History: oneRecordPerKey(),
			},
			{
				What:    "shared renewal failures",
				Size:    Number{Source: "not known yet (dispatch://INFRA-7052): the largest record of a role claim's failed renewal (internal/store/role_renewal_shared.go sharedRenewalRecord), which holds the error's text at a length that no code bounds"},
				Count:   &Number{Source: "not known yet (dispatch://INFRA-7052): ten times the most role claims whose renewal fails in one 20-minute age (ListenerStateMaxAge), one key for each machine, role and session: at most every claim that a live session renews, once the role bucket refuses writes"},
				History: oneRecordPerKey(),
			},
			{
				What:    "hand-back marks",
				Size:    Number{Value: strconv.Itoa(handBackMarkBytes), Source: "cmd/listener/lease_handback.go, handBackMark" + markNames},
				Count:   &Number{Source: "not known yet (dispatch://INFRA-7052): ten times the most listener processes that stop in one 20-minute age (ListenerStateMaxAge), one mark for each"},
				History: oneRecordPerKey(),
			},
			{
				What:    "standby marks",
				Size:    Number{Value: strconv.Itoa(standbyMarkBytes), Source: "cmd/listener/lease_standby.go, standbyMark" + markNames},
				Count:   &Number{Source: "not known yet (dispatch://INFRA-7052): ten times the most listener processes that join a held lease in one 20-minute age (ListenerStateMaxAge), one mark for each"},
				History: oneRecordPerKey(),
			},
			{
				What:    "ledger keys",
				Size:    Number{Value: "1133", Source: "internal/dedupe/kv.go, kvRecord: the plan's largest delivery record (dispatch://INFRA-7052/artifact/plan-md, decision 49, item 5)"},
				Count:   listenerLedgerKeys(),
				History: oneRecordPerKey(),
			},
		},
		Source: keyedSizingSource,
	}
}

func rowsINFRA557() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   ListenerStateBucket,
				History:  1,
				TTL:      ListenerStateMaxAge,
				MaxBytes: 192 << 20,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Writer:    "each machine's listener pods (internal/bus)",
			WriteRule: "a machine's delivery lease, its stopping pods' clean-hand-back marks, its waiting pods' standby marks, its delivery ledger and the failed renewals of role claims that its pods share, each expiring with the bucket's TTL",
			Source:    "cmd/listener/lease_bucket.go, openListenerState, at ListenerStateMaxAge; the byte limit is ⌈84,780 ledger keys × 1,133 B ÷ 0.5⌉ = 184 MiB and 8 MiB for the leases, the marks and the shared renewal failures, whose numbers are owed (" + listenerStateDecision + ")",
			Sizing:    listenerStateSizing(),
			Subjects:  listenerLedgerKeys(),
		},
	}
}
