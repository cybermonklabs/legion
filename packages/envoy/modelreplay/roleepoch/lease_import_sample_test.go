package roleepoch_test

import (
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

func TestTheOneHolderImportModelSample(t *testing.T) {
	traces := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main: "tests/models/role-epoch/lease_import.qnt", Module: "lease_import_sample", Seed: modelSeed,
		Traces: 30, Samples: 30, Steps: 30,
	})
	for _, trace := range traces {
		for _, state := range decodeImportTrace(t, trace) {
			checks := []struct {
				name  string
				check func(importState) string
			}{
				{"importedMessagesAccounted", importMessageLost},
				{"importedEndIsFinal", importAfterItsEnd},
				{"importedOnePublication", importUnderTwoPublications},
				{"importedLeaseHadProof", importLeaseWithoutProof},
			}
			for _, check := range checks {
				if broken := check.check(state.Imports); broken != "" {
					t.Fatalf("%s state %d (%s): %s: %s", trace.Name, state.index, state.Outcome.Name, check.name, broken)
				}
			}
			s := state.Imports
			if s.Stamp.State == "serving" && s.Bucket.Pending != 0 && s.Job.Kind != "move" {
				t.Fatalf("%s state %d: generation serves with pending import %d", trace.Name, state.index, s.Bucket.Pending)
			}
			for id, record := range s.Bucket.Records {
				if copy, found := s.namedCopy(id); found && copy.Anchor == 0 && record.Decision == "lost" {
					t.Fatalf("%s state %d: canonical copy %d is live but recorded lost", trace.Name, state.index, copy.Seq)
				}
			}
		}
	}
	t.Logf("checked %d import traces against six properties", len(traces))
}
