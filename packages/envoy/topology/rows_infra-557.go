package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

const keyedSizingSource = "dispatch://INFRA-7052/artifact/plan-md, s-limits step 2 (decision 48), over dispatch://INFRA-7052/spec#b-storage-bytes (R1): ten times a bound on every key the bucket keeps, times each key's largest record and its history depth, ÷ 0.5, rounded up to a MiB, and the 64 MiB floor where that is smaller"

const keyedRowsDecision = "dispatch://INFRA-7052/comment/c4e29965-8206-4afa-9679-7994672ba44f"

const listenerStateDecision = "dispatch://INFRA-6725/comment/62aaf842-7f7f-404a-93db-a2bb24f1034a (dispatch://INFRA-7052/artifact/plan-md@v126, decision 74 (2))"

const partFBranch = "cybermonklabs/legion#6206 at 0e2fb846"

const maxSessionToken = 128

var lastSeenRecordBytes = StoredRecordBytes(len("$KV."+LastSeenBucket+".seen.")+maxSessionToken, 0, len(`{"at":`)+20+len(`}`))

func listenerStateSizing() *Sizing {
	const none = "no code of this build writes a delivery-ledger key or a hand-back mark: the listener writes its lease (cmd/listener/lease.go) and its shared renewal failures (internal/store/role_renewal_shared.go) alone, until " + partFBranch + " merges, which brings their bound (" + listenerStateDecision + ")"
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
				What:    "ledger keys and hand-back marks",
				Size:    Number{Value: "0", Source: none},
				Count:   &Number{Value: "0", Source: none},
				History: oneRecordPerKey(),
			},
		},
		Source: keyedSizingSource,
	}
}

// lastSeenAge is how long LastSeenBucket keeps a record after its last write: the listener's last-seen
// window, two session ages, and its interest reaper's 15 minutes. A shorter one would lose the time of a
// session that the listener still answers for.
func lastSeenAge(inputs Inputs) time.Duration { return 2*inputs.SessionMaxAge + 15*time.Minute }

func lastSeenSizing(age time.Duration) *Sizing {
	window := 2 * time.Hour
	hold := (age + window - 1) / window * window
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
					Source: "nothing deletes a key, and the bucket's age, twice the session age and 15 minutes, 4 h 15 min at the default, removes it after its last write (" + partFBranch + ", cmd/listener/last_seen_bucket.go lastSeenAge: the last-seen window and the interest reaper's 15 minutes); rounded up to the whole 2-hour windows the rate is read over",
				},
				History: oneRecordPerKey(),
			},
		},
		Source: keyedSizingSource,
	}
}

func rowsINFRA557(inputs Inputs) []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   ListenerStateBucket,
				History:  1,
				TTL:      ListenerStateMaxAge,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Global:    true,
			Writer:    "each machine's listener pods (internal/bus)",
			WriteRule: "a machine's delivery lease, its stopping pods' clean-hand-back marks, its delivery ledger and the failed renewals of role claims that its pods share, each expiring with the bucket's TTL",
			Source:    "cmd/listener/lease_bucket.go, openListenerState, at ListenerStateMaxAge; the byte limit is Sizing's 64 MiB floor until the size and count of its leases and of its shared renewal failures stand (" + listenerStateDecision + ")",
			Sizing:    listenerStateSizing(),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   LastSeenBucket,
				History:  1,
				TTL:      lastSeenAge(inputs),
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Writer:    "every listener pod of the fleet (internal/bus)",
			WriteRule: "one seen.<session token> key per session, outliving the session's last-seen window, two session ages (Inputs.SessionMaxAge), by the interest reaper's 15 minutes",
			Source:    partFBranch + ", cmd/listener/last_seen_bucket.go lastSeenAge: 4 h 15 min at the listener's default session settings (" + keyedRowsDecision + ", item 1); the byte limit is Sizing's at that age, ⌈94,650 keys × 210 B ÷ 0.5⌉ = 38 MiB, so the 64 MiB floor",
			Sizing:    lastSeenSizing(lastSeenAge(inputs)),
		},
	}
}
