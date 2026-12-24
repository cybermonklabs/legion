package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// privateProjectsBranch is the branch whose Dispatch code writes PrivateProjectsBucket.
const privateProjectsBranch = "cybermonklabs/legion#6234 at a200cdf3"

// hubMaxPayload is the most bytes of headers and value one message may carry on the hub:
// nats-server 2.15.3's default max_payload (server/const.go MAX_PAYLOAD_SIZE), 1 MiB, since no hub
// sets max_payload (keyedRowsDecision, item 2).
const hubMaxPayload = 1 << 20

// privateProjectRecordBytes is the largest record of a PrivateProjectsBucket key of keyBytes bytes:
// its subject, $KV.envoy_private_projects.<key>, no header, since Dispatch writes each value with a
// plain put (#6234's privatebucket/client.go Handle.Put, nats.go v1.55.0 kv.go Put), and a value of
// at most the hub's max payload, which Encode checks (privatebucket/privatebucket.go:410-413). A
// delete's marker, headers alone, is smaller.
func privateProjectRecordBytes(keyBytes int) int {
	return recordBytes(len("$KV."+PrivateProjectsBucket+".")+keyBytes, 0, hubMaxPayload)
}

// dispatchProjectsReadAt is the time of testdata/dispatch-projects-2026-12-10.json's read of
// Dispatch's projects, the database's now() in that read: 2026-12-10T12:09:41.685038Z.
var dispatchProjectsReadAt = time.Date(2026, 12, 10, 12, 9, 41, 685_038_000, time.UTC)

// privateProjectsMaxBytes is PrivateProjectsBucket's byte limit. Its input, privateProjectsSizing,
// is 250 project keys of at most 1,048,643 B, limited-members and the key list of at most
// 1,048,648 B each, and the hold barrier's 91 B, 264,258,137 B, so the limit is ⌈264,258,137 ÷
// 0.7⌉ = 377,511,625 B, 360.02 MiB, rounded up to 361 MiB.
const privateProjectsMaxBytes = 361 << 20

// privateProjectsSizing is PrivateProjectsBucket's input, as keyedRowsDecision's item 2 bounds it:
// one key for each project that was ever closing or private, whose delete's marker replaces its
// record and stays, at ten times the projects of Dispatch's store; limited-members and the key
// list; and the hold barrier.
func privateProjectsSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What: "project keys",
				Size: Number{
					Value:  strconv.Itoa(privateProjectRecordBytes(10)),
					Source: privateProjectsBranch + ": a project's key matches contracts.ProjectKeyPattern, ^[A-Z][A-Z0-9]{1,9}$, which each put checks (privatebucket/privatebucket.go:103 projectKey, Project.check, Encode), so it is at most 10 bytes; Dispatch writes it with a plain put and no header (privatebucket/client.go Handle.Put, nats.go v1.55.0 kv.go Put); its value is at most 1 MiB, since Encode refuses a value over the connection's max payload (privatebucket/privatebucket.go:410-413) and no hub sets max_payload, so nats-server 2.15.3's default of 1 MiB applies (server/const.go MAX_PAYLOAD_SIZE; " + keyedRowsDecision + ", item 2); in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count: &Number{
					Value:       "250",
					Source:      "testdata/dispatch-projects-2026-12-10.json: Dispatch's store, its table public.projects read in a read-only transaction, held 25 projects, 0 of them not public, and ten times that is 250. Dispatch writes a key only for a project of its store while the project is closing or private, and deletes it once the project leaves that state (" + privateProjectsBranch + ", internal/dispatch/access/private_bucket.go deleteKey, privatebucket/client.go Handle.Delete, a nats.go delete). With History 1 the delete's marker replaces the key's record, and no purge and no marker TTL removes it, since a listener that missed a live delete reads the marker, so the bucket holds at most one record for each project that was ever closing or private (" + keyedRowsDecision + ", item 2)",
					Query:       "select now() as read_at, count(*) as projects, count(*) filter (where visibility is distinct from 'public') as not_public, max(length(key)) as longest_key from public.projects;",
					EvaluatedAt: dispatchProjectsReadAt,
				},
				History: oneRecordPerKey(),
			},
			{
				What: "limited-members and the key list",
				Size: Number{
					Value:  strconv.Itoa(privateProjectRecordBytes(len("limited-members"))),
					Source: privateProjectsBranch + ": the larger of the two keys, limited-members (privatebucket.LimitedMembersKey; key-list is privatebucket.KeyListKey), each written with a plain put and no header (privatebucket/client.go Handle.Put), each value at most 1 MiB, since Encode refuses a value over the connection's max payload (privatebucket/privatebucket.go:410-413) and no hub sets max_payload, so nats-server 2.15.3's default of 1 MiB applies (server/const.go MAX_PAYLOAD_SIZE); in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count:   &Number{Value: "2", Source: privateProjectsBranch + ", privatebucket/privatebucket.go: the one key LimitedMembersKey and the one key KeyListKey, neither of them a project key (" + keyedRowsDecision + ", item 2)"},
				History: oneRecordPerKey(),
			},
			holdBarrier(PrivateProjectsBucket),
		},
		Source: keyedSizingSource,
	}
}

// rowsINFRA3862 are INFRA-3862's rows: the private projects bucket.
func rowsINFRA3862() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   PrivateProjectsBucket,
				History:  1,
				MaxBytes: privateProjectsMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-3862",
			Writer:    "Dispatch, through the auth service's grant alone",
			WriteRule: "one key per closing or private project, its value the project's Slack channels and the people who see it, deleted once the project leaves that state with its delete marker kept; and the keys limited-members and key-list",
			Source:    "internal/bus.PrivateProjectsBucket, with no age, as " + privateProjectsBranch + "'s privatebucket.KeyValueConfig makes it; the byte limit is Sizing's, ⌈264,258,137 B ÷ 0.7⌉, rounded up to 361 MiB (" + keyedRowsDecision + ", item 2)",
			Sizing:    privateProjectsSizing(),
		},
	}
}
