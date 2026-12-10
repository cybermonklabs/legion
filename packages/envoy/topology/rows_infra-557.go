package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// keyedSizingSource is the rule of the input of a keyed bucket production does not hold.
const keyedSizingSource = "dispatch://INFRA-7052/artifact/plan-md, s-limits step 2 (decision 48), over dispatch://INFRA-7052/spec#b-storage-bytes (R1): ten times a bound on every key the bucket keeps, times each key's largest record and its history depth, ÷ 0.7, rounded up to a MiB, and the 64 MiB floor where that is smaller"

// keyedRowsDecision is INFRA-6725's architect's decision on the bounds of the five keyed rows,
// which each keyed row's sources cite by its item.
const keyedRowsDecision = "dispatch://INFRA-7052/comment/c4e29965-8206-4afa-9679-7994672ba44f"

// listenerStateCountDecision is that architect's later decision on ListenerStateBucket's keys: one
// read of the bucket's own subject count bounds them, in place of the lease and ledger counters of
// the decisions before it.
const listenerStateCountDecision = "dispatch://INFRA-7052/comment/1130fafc-b6a3-4372-9058-989ed2d847d6"

// The listener branches whose code writes the listener state and last-seen buckets: INFRA-557's
// lease, and its Part F, the delivery ledger, the clean-hand-back marks and the last-seen records.
const (
	leaseBranch = "cybermonklabs/legion#2404 at 27931d48"
	partFBranch = "cybermonklabs/legion#6206 at 0e2fb846"
)

// listenerStateMaxAge is ListenerStateBucket's TTL, the age #2404's lease_bucket.go creates the
// bucket at or raises it to: 20 minutes.
const listenerStateMaxAge = 20 * time.Minute

// lastSeenMaxAge is LastSeenBucket's TTL, the age #6206's last_seen_bucket.go creates the bucket at
// or raises it to at the listener's default session settings (its lastSeenMaxAge): the 4-hour
// last-seen window (session.DefaultLastSeenWindow) and the interest reaper's 15 minutes
// (store.InterestReapAllowance(store.InterestReapGrace)), 4 h 15 min.
const lastSeenMaxAge = 4*time.Hour + 15*time.Minute

// subjectsReadAt is the evaluation time of the subjects reading of
// testdata/measured-2026-12-10.json: 2026-12-10T01:36:35Z.
var subjectsReadAt = time.Unix(1796866595, 0).UTC()

// maxSessionToken is the most bytes of a session token, the key's part of a last-seen record: a
// plain id of at most 128 bytes, else = and 32 hex (#6206's dedupe.SessionToken).
const maxSessionToken = 128

// lastSeenRecordBytes is the largest record of a last-seen key: its subject,
// $KV.envoy_last_seen.seen.<session token>, and its value, {"at":<Unix milliseconds>}, which a
// plain put writes with no header (#6206's internal/session/lastseen.go recordSeen).
var lastSeenRecordBytes = recordBytes(len("$KV."+LastSeenBucket+".seen.")+maxSessionToken, 0, len(`{"at":`)+20+len(`}`))

// listenerStateSizing is ListenerStateBucket's input: every key the bucket keeps, the delivery
// ledger's keys, the machines' leases and the clean-hand-back marks, counted by one read of the
// bucket's own subject count, each at the largest record of the three kinds; and the hold barrier.
// With History 1 and the 20-minute age, that count is every key the bucket keeps
// (listenerStateCountDecision). Both numbers are owed: the read needs 7 full days of production
// running #6206's build, and the record size is the row's MaxValueSize, set once #6206 has merged.
// So the row keeps the 64 MiB floor meanwhile, and its part stops, as decision 48 says.
func listenerStateSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What:    "ledger keys, leases and hand-back marks",
				Size:    Number{Owed: "INFRA-7052: the largest record of the three kinds, the row's MaxValueSize with the key and its headers. MaxValueSize, which the server enforces on every value of the bucket, is the largest lease record a test builds (16 former boots, leaseFormerBootsMax, and the longest instance listenerInstance takes, 63 bytes), rounded up, and comes with that test once " + partFBranch + " has merged (" + keyedRowsDecision + ", item 5; " + listenerStateCountDecision + "). The code at #6206 bounds neither a lease nor a mark: each names the pod's instance, ENVOY_INSTANCE_ID or the host name, which no code there bounds in length (cmd/listener/main.go listenerInstance), and a lease record keeps every JSON key a newer build adds (cmd/listener/lease_record.go leaseRecordKeys), so only the hub's max payload bounds them"},
				Count:   &Number{Owed: "INFRA-7052: 10 × the 7-day maximum of max by (stream_name) (nats_stream_subject_count{namespace=\"envoy\",stream_name=\"KV_envoy_listener\"}), read once production has run " + partFBranch + "'s build for 7 full days: with History 1 and the 20-minute age (listenerStateMaxAge), that count is every ledger key, lease and hand-back mark the bucket keeps (" + listenerStateCountDecision + ")"},
				History: oneRecordPerKey(),
			},
			holdBarrier(ListenerStateBucket),
		},
		Source: keyedSizingSource,
	}
}

// lastSeenSizing is LastSeenBucket's input: one key per session, made at most as fast as the
// session bucket shows sessions written, and kept until the bucket's age removes it; and the hold
// barrier.
func lastSeenSizing() *Sizing {
	// window is the 2 hours the key rate is read over, the session bucket's age; a key stays
	// lastSeenMaxAge, which the hold rounds up to whole windows.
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
						Source:      "testdata/measured-2026-12-10.json, the subjects reading: KV_envoy_sessions held at most 3,155 keys in the 7 days. Every session whose registration was written in the 2 hours before an instant holds a key of the session bucket then, whose age is 2 hours (bus.SessionBucketMaxAge), and each registration write makes or rewrites its session's one seen. key (" + partFBranch + ", internal/session/lastseen.go recordSeen), so at most 3,155 keys are made in any 2 hours",
						Query:       `max by (stream_name) (max_over_time(nats_stream_subject_count{namespace="envoy"}[7d]))`,
						EvaluatedAt: subjectsReadAt,
					},
					Basis: Today,
				},
				Hold: &Number{
					Value:  strconv.Itoa(int(hold / time.Second)),
					Source: "nothing deletes a key, and the bucket's age, lastSeenMaxAge, removes it 4 h 15 min after its last write: the age the listener creates the bucket at or raises it to (" + partFBranch + ", cmd/listener/last_seen_bucket.go lastSeenMaxAge: the 4-hour last-seen window and the interest reaper's 15 minutes); rounded up to the whole 2-hour windows the rate is read over",
				},
				History: oneRecordPerKey(),
			},
			holdBarrier(LastSeenBucket),
		},
		Source: keyedSizingSource,
	}
}

// rowsINFRA557 are INFRA-557's rows: the listener state and last-seen buckets, which production
// does not hold, so each states a bound on every key it keeps and takes the 64 MiB floor where that
// bound ÷ 0.7 is smaller.
func rowsINFRA557() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   ListenerStateBucket,
				History:  1,
				TTL:      listenerStateMaxAge,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-557",
			Writer:    "each machine's listener pods (internal/bus)",
			WriteRule: "a machine's delivery lease (ListenerLeaseKey), its stopping pods' clean-hand-back marks and its delivery ledger, each expiring with the bucket's TTL",
			Source:    leaseBranch + ", cmd/listener/lease_bucket.go, ensureAgedBucket and listenerStateMaxAge; the byte limit is Sizing's, and the 64 MiB floor while its key count and its largest record are owed (" + listenerStateCountDecision + ")",
			Sizing:    listenerStateSizing(),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   LastSeenBucket,
				History:  1,
				TTL:      lastSeenMaxAge,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-557",
			Writer:    "every listener pod of the fleet (internal/bus)",
			WriteRule: "one seen.<session token> key per session, outliving the session's 4-hour last-seen window by the interest reaper's 15 minutes",
			Source:    partFBranch + ", cmd/listener/last_seen_bucket.go lastSeenMaxAge: 4 h 15 min at the listener's default session settings (" + keyedRowsDecision + ", item 1); the byte limit is Sizing's, ⌈94,650 keys × 210 B + the hold barrier's 84 B ÷ 0.7⌉ = 28 MiB, so the 64 MiB floor",
			Sizing:    lastSeenSizing(),
		},
	}
}
