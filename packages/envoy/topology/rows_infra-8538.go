package topology

import "github.com/nats-io/nats.go"

func rowsINFRA8538() []Store {
	return []Store{roleStore(RoleLeaseBucket), roleStore(RoleSuccessionBucket)}
}

func roleStore(bucket string) Store {
	count := "INFRA-8538: retained admissions A(t), unanswered outcomes U_answer(t), other role records O(t), and the distinct-role population and growth at ten times; send and refusal rates and the 230-second and 870-second marker populations remain unmeasured"
	if bucket == RoleSuccessionBucket {
		count = "INFRA-8538: the retained succession-link and checkpoint populations and their growth at ten times"
	}
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:   bucket,
			History:  1,
			Storage:  nats.FileStorage,
			Replicas: Replicas,
		},
		AllowAtomic: true,
		NoRollup:    true,
		Owner:       "INFRA-8538",
		Writer:      "the role service",
		WriteRule:   "role lease, admission, generation, succession and checkpoint records, conditional on their revisions, with one version per key and no age or per-message TTL",
		Source:      "rolelease's lease and succession storage contract: history 1, atomic batches, no age limit, no per-message TTL and rollups refused",
		Sizing: &Sizing{
			Terms: []Term{{
				What:    "retained role records",
				Size:    Number{Owed: "INFRA-8538: the largest encoded record of each persisted kind, its key and write headers included, with bounded codec lists and the envelope-size distribution"},
				Count:   &Number{Owed: count},
				History: oneRecordPerKey(),
			}},
			Source: "the role-bucket retained-stock model at ten times, with half of the byte limit free; no measured bound is available",
		},
	}
}
