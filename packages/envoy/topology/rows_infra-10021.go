package topology

import (
	"strconv"

	"github.com/nats-io/nats.go"
)

const privacyAnswerWriter = "internal/bus/privacy_answer.go, WritePrivacyAnswer"

const noSessionUseFloor = "internal/bus/session_use_floor_names.go, SessionUseFloorKey: no program of this release writes the key"

func privacyAnswerSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What: "the privacy answer",
				Size: Number{
					Value:  strconv.Itoa(StoredRecordBytes(len("$KV."+PrivacyAnswerBucket+".answer"), kvUpdateHeader, len("restricted"))),
					Source: privacyAnswerWriter + ": a put of \"restricted\", the longer of the two answers, at the last revision, whose header holds Nats-Expected-Last-Subject-Sequence with a revision of at most 20 digits; in nats-server 2.15.4's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count:   &Number{Value: "1", Source: privacyAnswerWriter + ": the one key bus.PrivacyAnswerKey"},
				History: oneRecordPerKey(),
			},
			{
				What:    "the session-use floor",
				Size:    Number{Value: "0", Source: noSessionUseFloor},
				Count:   &Number{Value: "0", Source: noSessionUseFloor},
				History: oneRecordPerKey(),
			},
		},
		Source: keyedSizingSource,
	}
}

func rowsINFRA10021() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   PrivacyAnswerBucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-10021",
			Writer:    "Dispatch's privacy answer (" + privacyAnswerWriter + "), and the topology Job after a loss (infra/topology/word.go, writeRestricted)",
			WriteRule: "one key, answer, its value \"open\" or \"restricted\": whether anything on the deployment is private; the topology Job writes \"restricted\" alone, at revision 0, into a store that it makes again after a loss. A second key, session_use_floor, is Dispatch's alone, and no program of this release writes it",
			Source:    "internal/bus/privacy_answer.go, Dispatch's stored privacy answer; the byte limit is Sizing's 64 MiB floor; not backed up, since an old answer could say open where a project has become private",
			Subjects:  &Number{Value: "2", Source: "the bucket's two keys, answer and session_use_floor, whatever the load"},
			Sizing:    privacyAnswerSizing(),
		},
	}
}
