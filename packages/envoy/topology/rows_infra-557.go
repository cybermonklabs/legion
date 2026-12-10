package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// keyedSizingSource is the rule of the input of a keyed bucket production does not hold.
const keyedSizingSource = "dispatch://INFRA-7052/artifact/plan-md, s-limits step 2 (decision 48), over dispatch://INFRA-7052/spec#b-storage-bytes (R1): ten times a bound on every key the bucket keeps, times each key's largest record and its history depth, ÷ 0.7, rounded up to a MiB, and the 64 MiB floor where that is smaller"

// The listener branches whose code writes the listener state and last-seen buckets: INFRA-557's
// lease, and its Part F, the delivery ledger, the clean-hand-back marks and the last-seen records.
const (
	leaseBranch = "cybermonklabs/legion#2404 at 27931d48"
	partFBranch = "cybermonklabs/legion#6206 at 0e2fb846"
)

// listenerStateMaxAge is ListenerStateBucket's TTL, the age #2404's lease_bucket.go creates the
// bucket at or raises it to: 20 minutes.
const listenerStateMaxAge = 20 * time.Minute

// notificationConsumersReadAt is the evaluation time of
// testdata/notification-consumers-2026-12-10.json: 2026-12-10T11:07:00Z.
var notificationConsumersReadAt = time.Unix(1796900820, 0).UTC()

// subjectsReadAt is the evaluation time of the subjects reading of
// testdata/measured-2026-12-10.json: 2026-12-10T01:36:35Z.
var subjectsReadAt = time.Unix(1796866595, 0).UTC()

// The largest ledger key's parts: a listener's durable is at most 255 bytes
// (bus.CheckListenerMachineID, which the listener's configuration runs), at most three times that
// as one token of the bucket's keys (bus.listenerStateToken), the dedupe key's 32 hex digits, and a
// session token of at most 128 bytes (#6206's dedupe.SessionToken).
const (
	maxDurableToken = 3 * 255
	maxSessionToken = 128
)

// ledgerRecordBytes is the largest record of a delivery ledger key: its subject,
// $KV.envoy_listener.delivery.<durable>.<32 hex>.<session token>, the create's or update's
// expected-revision header (kvUpdateHeader), and its value, {"state":"attempted","boot":"<16
// hex>","at":<Unix milliseconds>}, the largest of the ledger's three writes: its delete carries a
// longer header and no value, and its put no header (#6206's internal/dedupe/kv.go).
var ledgerRecordBytes = recordBytes(
	len("$KV."+ListenerStateBucket+".delivery.")+maxDurableToken+len(".")+32+len(".")+maxSessionToken,
	kvUpdateHeader,
	len(`{"state":"attempted","boot":"`)+16+len(`","at":`)+20+len(`}`),
)

// lastSeenRecordBytes is the largest record of a last-seen key: its subject,
// $KV.envoy_last_seen.seen.<session token>, and its value, {"at":<Unix milliseconds>}, which a
// plain put writes with no header (#6206's internal/session/lastseen.go recordSeen).
var lastSeenRecordBytes = recordBytes(len("$KV."+LastSeenBucket+".seen.")+maxSessionToken, 0, len(`{"at":`)+20+len(`}`))

// listenerStateSizing is ListenerStateBucket's input: each machine's delivery lease, the
// clean-hand-back marks of its stopping pods, its delivery ledger, and the hold barrier. A lease
// record and a mark name a pod's instance, which no code bounds in length, and no code bounds or
// production measures the rate of the marks or of the ledger's keys, so those numbers are owed.
func listenerStateSizing() *Sizing {
	hold := func(why string) *Number {
		return &Number{Value: strconv.Itoa(int(listenerStateMaxAge / time.Second)), Source: why + "; the bucket's 20-minute age (listenerStateMaxAge) removes it"}
	}
	return &Sizing{
		Terms: []Term{
			{
				What: "delivery leases",
				Size: Number{Owed: "INFRA-557: a bound on a lease record's bytes. Its value names the holding pod's instance, ENVOY_INSTANCE_ID or the host name, which no code bounds in length (" + partFBranch + ", cmd/listener/main.go listenerInstance), and keeps every key a newer build adds (cmd/listener/lease_record.go leaseRecord), so only the hub's max payload bounds it"},
				Count: &Number{
					Value:       "29140",
					Source:      "one lease key per listener machine, lease.<its durable> (internal/bus ListenerLeaseKey; natsgrant.ListenerState grants each machine its own lease key alone), which nothing deletes and the bucket's 20-minute age removes (" + leaseBranch + ", cmd/listener/lease.go). A machine whose lease the bucket keeps ran a listener in those 20 minutes, which binds its durable listener-<machine id> on ENVOY_NOTIFICATIONS once it holds the lease (internal/bus ListenerDurable) and keeps it 7 days idle (cmd/listener/durable.go consumerInactiveThreshold), so those machines are at most the stream's consumers: 2,914 at most in the 7 days before the reading (testdata/notification-consumers-2026-12-10.json), and ten times that is 29,140",
					Query:       `max by (stream_name) (max_over_time(nats_stream_consumer_count{namespace="envoy",stream_name="ENVOY_NOTIFICATIONS"}[7d]))`,
					EvaluatedAt: notificationConsumersReadAt,
				},
				History: oneRecordPerKey(),
			},
			{
				What: "clean-hand-back marks",
				Size: Number{Owed: "INFRA-557: a bound on a mark's bytes. Its value names the writing pod's instance, ENVOY_INSTANCE_ID or the host name, which no code bounds in length (" + partFBranch + ", cmd/listener/lease_handback.go handBackMark)"},
				Rate: &Rate{
					Number: Number{Owed: "INFRA-557: the rate of graceful lease releases, each of which writes one mark handback.<durable>.<revision> (" + partFBranch + ", cmd/listener/lease_handback.go MarkHandBack); no code bounds it, and no production listener writes the marks"},
					Basis:  Today,
				},
				Hold:    hold("nothing deletes a mark (" + partFBranch + ", cmd/listener/lease_handback.go)"),
				History: oneRecordPerKey(),
			},
			{
				What: "delivery ledger records",
				Size: Number{
					Value:  strconv.Itoa(ledgerRecordBytes),
					Source: partFBranch + ", internal/dedupe/kv.go: the key delivery.<durable>.<32 hex of the dedupe key>.<session token>, the durable at most 255 bytes (internal/bus CheckListenerMachineID) and three times that escaped (listenerStateToken), the session token at most 128 (SessionToken); the value kvRecord, {\"state\":\"attempted\",\"boot\":\"<16 hex>\",\"at\":<int64>}, at most 73 bytes, under a create's or update's 71-byte expected-revision header (nats.go v1.55.0 kv.go update); in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Rate: &Rate{
					Number: Number{Owed: "INFRA-557: the rate of new (dedupe key, session) pairs the listener's delivery paths ask the ledger for, one key each (" + partFBranch + ", internal/dedupe/kv.go Attempt); no code bounds it, and no production listener writes the ledger"},
					Basis:  Today,
				},
				Hold:    hold("a record stays until its pair's Clear deletes it (" + partFBranch + ", internal/dedupe/kv.go)"),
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
					Value:  "21600",
					Source: "nothing deletes a key, and the bucket's age removes it 4 h 15 min after its last write, the age the listener creates the bucket at or raises it to (" + partFBranch + ", cmd/listener/last_seen_bucket.go lastSeenMaxAge: the 4-hour last-seen window and the interest reaper's 15 minutes); rounded up to the 3 whole 2-hour windows the rate is read over, 21,600 s",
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
			Source:    leaseBranch + ", cmd/listener/lease_bucket.go, ensureAgedBucket and listenerStateMaxAge; the byte limit is Sizing's",
			Sizing:    listenerStateSizing(),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   LastSeenBucket,
				History:  1,
				TTL:      4 * time.Hour,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-557",
			Writer:    "every listener pod of the fleet (internal/bus)",
			WriteRule: "one seen.<session token> key per session, outliving the session's 4-hour last-seen window",
			Source:    "internal/bus.LastSeenBucket: 4 hours at the listener's default session settings; the byte limit is Sizing's, ⌈94,650 keys × 210 B + the hold barrier's 84 B ÷ 0.7⌉ = 28 MiB, so the 64 MiB floor",
			Sizing:    lastSeenSizing(),
		},
	}
}
