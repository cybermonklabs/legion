package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

const keyedSizingSource = "dispatch://INFRA-7052/artifact/plan-md, s-limits step 2 (decision 48), over dispatch://INFRA-7052/spec#b-storage-bytes (R1): ten times a bound on every key the bucket keeps, times each key's largest record and its history depth, ÷ 0.5, rounded up to a MiB, and the 64 MiB floor where that is smaller"

const keyedRowsDecision = "dispatch://INFRA-7052/comment/c4e29965-8206-4afa-9679-7994672ba44f"

const listenerStateNoWriterDecision = "dispatch://INFRA-6725/comment/62aaf842-7f7f-404a-93db-a2bb24f1034a (dispatch://INFRA-7052/artifact/plan-md@v126, decision 74 (2))"

const (
	leaseBranch = "cybermonklabs/legion#2404 at 27931d48"
	partFBranch = "cybermonklabs/legion#6206 at 0e2fb846"
)

const listenerStateMaxAge = 20 * time.Minute

const lastSeenMaxAge = 4*time.Hour + 15*time.Minute

const maxSessionToken = 128

var lastSeenRecordBytes = StoredRecordBytes(len("$KV."+LastSeenBucket+".seen.")+maxSessionToken, 0, len(`{"at":`)+20+len(`}`))

func listenerStateSizing() *Sizing {
	const none = "no code of this build writes the bucket: no listener opens it yet (internal/bus ListenerStateBucket), so it holds no lease, delivery-ledger key or hand-back mark until " + partFBranch + " merges, which brings their bound (" + listenerStateNoWriterDecision + ")"
	return &Sizing{
		Terms: []Term{
			{
				What:    "ledger keys, leases and hand-back marks",
				Size:    Number{Value: "0", Source: none},
				Count:   &Number{Value: "0", Source: none},
				History: oneRecordPerKey(),
			},
			holdBarrier(ListenerStateBucket),
		},
		Source: keyedSizingSource,
	}
}

func lastSeenSizing() *Sizing {
	window := 2 * time.Hour
	hold := (lastSeenMaxAge + window - 1) / window * window
	return &Sizing{
		Terms: []Term{
			{
				What: "last-seen records",
				Size: Number{
					Value:  strconv.Itoa(lastSeenRecordBytes),
					Source: partFBranch + ", internal/session/lastseen.go recordSeen: a plain put of {\"at\":<int64 Unix milliseconds>}, at most 27 bytes, on seen.<session token>, the token at most 128 bytes (internal/dedupe/kv.go SessionToken: a plain id of at most 128 bytes, else = and 32 hex); in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Rate: &Rate{
					Number: Number{
						Value:       "3155/7200",
						Source:      "testdata/measured-2026-12-10.json, the subjects reading: KV_envoy_sessions held at most 3,155 keys in the 7 days. Every session whose registration was written in the 2 hours before an instant holds a key of the session bucket then, whose age is 2 hours (internal/bus.SessionBucketMaxAge), and each registration write makes or rewrites its session's one seen. key (" + partFBranch + ", internal/session/lastseen.go recordSeen), so at most 3,155 keys are made in any 2 hours",
						Query:       `max by (stream_name) (max_over_time(nats_stream_subject_count{namespace="envoy"}[7d]))`,
						EvaluatedAt: subjectsReadAt,
					},
					Basis: Today,
				},
				Hold: &Number{
					Value:  strconv.Itoa(int(hold / time.Second)),
					Source: "nothing deletes a key, and the bucket's age, 4 h 15 min, removes it after its last write: the age the listener creates the bucket at or raises it to (" + partFBranch + ", cmd/listener/last_seen_bucket.go lastSeenMaxAge: the 4-hour last-seen window and the interest reaper's 15 minutes); rounded up to the whole 2-hour windows the rate is read over",
				},
				History: oneRecordPerKey(),
			},
			holdBarrier(LastSeenBucket),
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
				TTL:      listenerStateMaxAge,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-557",
			Writer:    "each machine's listener pods (internal/bus)",
			WriteRule: "a machine's delivery lease, its stopping pods' clean-hand-back marks and its delivery ledger, each expiring with the bucket's TTL",
			Source:    leaseBranch + ", cmd/listener/lease_bucket.go, ensureAgedBucket and listenerStateMaxAge; the byte limit is Sizing's 64 MiB floor, since no code of this build writes the bucket (" + listenerStateNoWriterDecision + ")",
			Sizing:    listenerStateSizing(),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   LastSeenBucket,
				History:  1,
				TTL:      lastSeenMaxAge,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-557",
			Writer:    "every listener pod of the fleet (internal/bus)",
			WriteRule: "one seen.<session token> key per session, outliving the session's 4-hour last-seen window by the interest reaper's 15 minutes",
			Source:    partFBranch + ", cmd/listener/last_seen_bucket.go lastSeenMaxAge: 4 h 15 min at the listener's default session settings (" + keyedRowsDecision + ", item 1); the byte limit is Sizing's, ⌈94,650 keys × 210 B + the hold barrier's 84 B ÷ 0.5⌉ = 38 MiB, so the 64 MiB floor",
			Sizing:    lastSeenSizing(),
		},
	}
}
