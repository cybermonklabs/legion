package topology_test

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// retirementFaults are the settings of the retirement bucket's row that would let its one key be
// written again, removed or lost, or that its readers cannot read under.
func retirementFaults(row topology.Store) []string {
	config := row.CreateConfig()
	var found []string
	add := func(fault bool, format string, args ...any) {
		if fault {
			found = append(found, fmt.Sprintf(format, args...))
		}
	}
	add(row.Owner != "INFRA-7057", "owner %s", row.Owner)
	add(!row.BackedUp, "no backup")
	add(config.MaxMsgsPerSubject != 1, "%d records a key", config.MaxMsgsPerSubject)
	add(config.MaxAge != 0, "an age of %s", config.MaxAge)
	add(config.Discard != nats.DiscardNew, "discard %s", config.Discard)
	add(!config.DiscardNewPerSubject, "no discard new per subject")
	add(config.AllowRollup, "roll-ups")
	add(!config.AllowDirect, "no direct gets")
	add(!config.DenyDelete, "deletes")
	add(!config.DenyPurge, "purges")
	add(config.Replicas != 3, "%d copies", config.Replicas)
	add(config.MaxBytes <= 0, "no byte limit")
	add(config.SubjectDeleteMarkerTTL != 0 || config.AllowMsgTTL, "a setting by which the server writes or expires a key")
	return found
}

func TestTheRetirementBucketTakesOneWriteOfItsKeyForEver(t *testing.T) {
	t.Parallel()
	name := "KV_" + topology.RetirementsBucket
	if name != "KV_envoy_retirements" || topology.RetirementKey != "legacy-relay" {
		t.Fatalf("the table names the retirement record %s in %s", topology.RetirementKey, name)
	}
	if found := retirementFaults(rowNamed(t, name)); len(found) > 0 {
		t.Fatalf("%s's row holds %v", name, found)
	}
	for _, control := range []struct {
		name   string
		change func(*topology.Store)
	}{
		{"no mark for backup", func(row *topology.Store) { row.BackedUp = false }},
		{"history 2", func(row *topology.Store) { row.Bucket.History = 2 }},
		{"one copy", func(row *topology.Store) { row.Bucket.Replicas = 1 }},
	} {
		row := rowNamed(t, name)
		control.change(&row)
		if found := retirementFaults(row); len(found) != 1 {
			t.Errorf("control: with %s the check names %v, want one fault", control.name, found)
		}
	}
	row := rowNamed(t, name)
	row.WriteOnce = false
	if found := retirementFaults(row); len(found) != 3 {
		t.Errorf("control: a row whose keys take a second write is named %v, want its discard, its roll-ups and its purges", found)
	}
}
