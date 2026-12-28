package topology

import (
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

const privateProjectsWriter = "internal/bus/private_projects_writer.go, PrivateProjects.Sync"

const privateProjectKeyBytes = 10

const privateProjectDeleteHeader = len("NATS/1.0\r\n") + len("KV-Operation: DEL\r\n") + len("Nats-Expected-Last-Subject-Sequence: ") + 20 + len("\r\n") + len("\r\n")

var dispatchProjectsReadAt = time.Date(2026, 12, 10, 12, 9, 41, 685_038_000, time.UTC)

func privateProjectsSizing() *Sizing {
	subject := len("$KV."+PrivateProjectsBucket+".") + privateProjectKeyBytes
	put := StoredRecordBytes(subject, 0, len("private"))
	marker := StoredRecordBytes(subject, privateProjectDeleteHeader, 0)
	return &Sizing{
		Terms: []Term{
			{
				What: "project keys",
				Size: Number{
					Value:  strconv.Itoa(max(put, marker)),
					Source: privateProjectsWriter + ": a project's key matches contracts.ProjectKeyPattern, ^[A-Z][A-Z0-9]{1,9}$, at most 10 bytes; the larger of its put, a plain put of \"private\" with no header, and its delete marker, a delete conditional on the key's last revision (KeyValue.DeleteWithin with jetstream.LastRevision), whose header holds KV-Operation: DEL and Nats-Expected-Last-Subject-Sequence with a revision of at most 20 digits; in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count: &Number{
					Value:       "250",
					Source:      "testdata/dispatch-projects-2026-12-10.json: Dispatch's store, its table public.projects read in a read-only transaction, held 25 projects, and ten times that is 250. Dispatch puts a key for a project while it is private and deletes it once it is not; with History 1 the delete's marker replaces the key's record and nothing removes it, so the bucket holds at most one record for each project that was ever private (" + privateProjectsWriter + ")",
					Query:       "select now() as read_at, count(*) as projects, count(*) filter (where visibility is distinct from 'public') as not_public, max(length(key)) as longest_key from public.projects;",
					EvaluatedAt: dispatchProjectsReadAt,
				},
				History: oneRecordPerKey(),
			},
			{
				What: "the synced key",
				Size: Number{
					Value:  strconv.Itoa(StoredRecordBytes(len("$KV."+PrivateProjectsBucket+".synced"), 0, len("2006-01-02T15:04:05.999999999Z"))),
					Source: privateProjectsWriter + ": a plain put of the pass's time, RFC 3339 with nanoseconds in UTC, at most 30 bytes, on bus.PrivateProjectsSyncedKey; in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count:   &Number{Value: "1", Source: privateProjectsWriter + ": the one key bus.PrivateProjectsSyncedKey"},
				History: oneRecordPerKey(),
			},
			holdBarrier(PrivateProjectsBucket),
		},
		Source: keyedSizingSource,
	}
}

func rowsINFRA9386() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   PrivateProjectsBucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			NoRollup:  true,
			Owner:     "INFRA-9386",
			Writer:    "Dispatch's private-projects writer (" + privateProjectsWriter + ")",
			WriteRule: "one key per private project, its value \"private\", deleted once the project is not private with its delete marker kept, and the key synced, the time of the writer's last pass that changed the bucket",
			Source:    "internal/bus/private_projects_writer.go, Dispatch's private-projects writer; the byte limit is Sizing's 64 MiB floor",
			Sizing:    privateProjectsSizing(),
		},
	}
}
