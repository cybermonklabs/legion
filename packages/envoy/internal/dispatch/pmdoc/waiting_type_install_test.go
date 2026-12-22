package pmdoc

import (
	"maps"
	"slices"
	"testing"
)

//nolint:paralleltest // it installs the process-wide manifest.
func TestTheWaitingTypeContractInstallsTheStoresOfTheReleasesBesideIt(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)

	before := embedded.schema
	before.Types = slices.Clone(before.Types)
	for i := range before.Types {
		before.Types[i].WaitsOnPerson = false
	}
	if err := Install(before); err != nil {
		t.Fatalf("install the store of the release before, which flags no waiting type: %v", err)
	}
	if TypeWaitsOnPerson("ask") || len(WaitingTypes()) != 0 {
		t.Fatalf("after the store of the release before, waiting types = %v; want none", WaitingTypes())
	}

	// The later release's store adds poll, a type that waits on a person, and so lists it among
	// the parents of reading. This build drops poll (asOfVersion) and must drop it from those
	// parents too, or the manifest it installs is one compileManifest refuses, and a rollback to
	// this build would fail at boot.
	later := embedded.schema
	newer := later.Version + 1
	later.Version = newer
	later.Types = slices.Clone(later.Types)
	found, listed := false, false
	for i := range later.Types {
		if later.Types[i].Name == "reading" {
			later.Types[i].Parents = append(slices.Clone(later.Types[i].Parents), "poll")
			listed = true
			continue
		}
		if later.Types[i].Name != "ask" {
			continue
		}
		attrs := slices.Clone(later.Types[i].Attributes)
		for j := range attrs {
			if attrs[j].Name != "state" {
				continue
			}
			attrs[j].Choices = slices.Insert(slices.Clone(attrs[j].Choices), 1, "withdrawn")
			attrs[j].ChoiceVersions = maps.Clone(attrs[j].ChoiceVersions)
			if attrs[j].ChoiceVersions == nil {
				attrs[j].ChoiceVersions = map[string]BlockElementVersions{}
			}
			attrs[j].ChoiceVersions["withdrawn"] = BlockElementVersions{Since: newer, CreatableSince: newer}
			found = true
		}
		attrs = append(attrs, BlockAttribute{Name: "withdrawn_by", BlockAttributeSchema: BlockAttributeSchema{
			Kind: BlockAttributeActor, Server: true, Since: newer, CreatableSince: newer,
		}})
		later.Types[i].Attributes = attrs
	}
	if !found {
		t.Fatal("the embedded ask has no state attribute")
	}
	if !listed {
		t.Fatal("the embedded manifest has no reading type")
	}
	later.Types = append(later.Types, BlockTypeSchema{
		Name: "poll", Content: BlockContentParagraphsOptionalBulletList, Render: "host", WaitsOnPerson: true,
		Since: newer, CreatableSince: newer,
	})
	if err := Install(later); err != nil {
		t.Fatalf("install a store at version %d that a later release migrated: %v", newer, err)
	}
	if !TypeWaitsOnPerson("ask") || !slices.Equal(WaitingTypes(), []string{"ask"}) {
		t.Fatalf("after the later release's store, waiting types = %v; want [ask]", WaitingTypes())
	}
}
