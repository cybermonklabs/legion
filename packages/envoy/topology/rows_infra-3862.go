package topology

import "github.com/nats-io/nats.go"

// privateProjectsBranch is the branch whose Dispatch code writes PrivateProjectsBucket.
const privateProjectsBranch = "cybermonklabs/legion#6234 at a200cdf3"

// privateProjectsSizing is PrivateProjectsBucket's input: a key per closing or private project,
// limited-members and the key list, whose deleted keys' markers the bucket keeps for good, so no
// finite bound on its keys is known; and the hold barrier.
func privateProjectsSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What:    "project keys, limited-members and the key list",
				Size:    Number{Owed: "INFRA-3862: a bound on a key's length. A project's key is its Dispatch project key, which no code bounds in length; a value is at most the connection's max payload (" + privateProjectsBranch + ", privatebucket/privatebucket.go Encode)"},
				Count:   &Number{Owed: "INFRA-3862: a finite bound on the keys. Dispatch keeps one key per closing or private project, limited-members and key-list, and deletes a project's key once the project leaves that state (" + privateProjectsBranch + ", internal/dispatch/access/private_bucket.go deleteKey, privatebucket/client.go Handle.Delete, a nats.go delete), whose marker the bucket keeps for good, since it has no age (privatebucket/privatebucket.go Config)"},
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
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-3862",
			Writer:    "Dispatch, through the auth service's grant alone",
			WriteRule: "one key per private project, its value the project's repositories; the key exists exactly while the project is private",
			Source:    "internal/bus.PrivateProjectsBucket; the byte limit is Sizing's, and the 64 MiB floor while its keys have no finite bound",
			Sizing:    privateProjectsSizing(),
		},
	}
}
