package topology

import (
	"strconv"

	"github.com/nats-io/nats.go"
)

const retirementsSource = "dispatch://INFRA-7052/comment/0da2b17a-c1fa-46cd-99b9-a7e49da14d9b (INFRA-7057's values), with dispatch://INFRA-7052/comment/d3bc32d5-5663-463e-bec7-cfc0c2273d45, decision 2, and dispatch://INFRA-7057/comment/8bb348fc-ec36-435c-8725-aeeaacad9453, decision 4"

const retirementValueBytes = 256

func retirementsSizing() *Sizing {
	return &Sizing{
		Terms: []Term{{
			What: "the retirement record",
			Size: Number{
				Value:  strconv.Itoa(recordBytes(len("$KV."+RetirementsBucket+"."+RetirementKey), kvUpdateHeader, retirementValueBytes)),
				Source: retirementsSource + ": the one key " + RetirementKey + ", a value of at most 256 bytes, under the 71-byte expected-revision header of a create; in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
			},
			Count:   &Number{Value: "1", Source: retirementsSource + ": one write, ever, and no hold barrier (dispatch://INFRA-7052/spec#b-storage-bytes, R1)"},
			History: oneRecordPerKey(),
		}},
		Source: keyedSizingSource,
	}
}

func rowsINFRA7057() []Store {
	return []Store{{
		Bucket: &nats.KeyValueConfig{
			Bucket:   RetirementsBucket,
			History:  1,
			MaxBytes: floorMaxBytes,
			Storage:  nats.FileStorage,
			Replicas: Replicas,
		},
		WriteOnce: true,
		Owner:     "INFRA-7057",
		Writer:    "the operator, in the legacy relay's retirement step, while the broker's retirement window is open (natsgrant.OperatorPhaseRetirement)",
		WriteRule: "the one key " + RetirementKey + ", written once ever: it records that the legacy relay is retired",
		BackedUp:  true,
		Subjects:  &Number{Value: "1", Source: retirementsSource + ": one key, the only one a grant writes"},
		Source:    retirementsSource + ": history 1, no age, discard new with discard_new_per_subject, roll-ups off, deletes and purges refused, direct gets on and a mark for backup; the byte limit is Sizing's 64 MiB floor",
		Sizing:    retirementsSizing(),
	}}
}
