//go:build testhooks

package schemanodes

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it installs schemas and uses the process-wide schema read hook.
func TestAnInstallRacingFirstStartupCannotClaimLegacyTrees(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	database := storetest.Open(t)
	current, baseline, err := readForInstall(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := pmdoc.InstallWithBaseline(current, baseline); err != nil {
		t.Fatal(err)
	}
	legacy := pmdoc.ServedSchema()
	if legacy.StorageIdentity() != "" || !legacy.MatchesStoredDigest("") {
		t.Fatal("the deployment schema cannot read legacy trees and versions")
	}
	var saved string
	if err := database.Pool.QueryRow(t.Context(), `select snapshot::text from block_schema_baseline where singleton`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	installed := false
	afterAttributeNodesRead = func() {
		if installed {
			return
		}
		installed = true
		if _, err := database.Pool.Exec(t.Context(), `update graph_nodes
			set attributes = (attributes - 'creatable_since') || jsonb_build_object('default', 'warning')
			where kind = 'attribute' and id = 'callout/kind'`); err != nil {
			t.Errorf("install the schema while startup reads: %v", err)
		}
	}
	t.Cleanup(func() { afterAttributeNodesRead = nil })
	if err := InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatalf("the startup read overtaken by an install: %v", err)
	}
	if !installed || pmdoc.ServedSchema().Digest() != legacy.Digest() {
		t.Fatal("the startup read mixed the two database snapshots")
	}
	afterAttributeNodesRead = nil
	if err := InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	later := pmdoc.ServedSchema()
	if later.StorageIdentity() == "" || later.MatchesStoredDigest("") || later.Digest() == legacy.Digest() {
		t.Fatal("the later schema claimed legacy spelling after first startup")
	}
	if err := pmdoc.Install(current); err != nil {
		t.Fatal(err)
	}
	if err := InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	if restarted := pmdoc.ServedSchema(); restarted.Digest() != later.Digest() || restarted.StorageIdentity() != later.StorageIdentity() {
		t.Fatal("a restart changed the later schema's durable identity")
	}
	var stillSaved string
	if err := database.Pool.QueryRow(t.Context(), `select snapshot::text from block_schema_baseline where singleton`).Scan(&stillSaved); err != nil {
		t.Fatal(err)
	}
	if stillSaved != saved {
		t.Fatal("a later install moved the deployment baseline")
	}
	var manifest pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Types[0].Name != current.Types[0].Name {
		t.Fatal("the baseline reader changed the manifest's type order")
	}
}

//nolint:paralleltest // it installs block schemas for the whole process.
func TestAnOlderBuildProjectsFutureBaselineAttributesBeforeComparingIdentity(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	database := storetest.Open(t)
	var raw []byte
	if err := database.Pool.QueryRow(t.Context(), `select snapshot from block_schema_baseline where singleton`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var snapshot baselineSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Version = pmdoc.BuiltSchemaVersion() + 1
	for index := range snapshot.Attributes {
		var attributes map[string]any
		if err := json.Unmarshal(snapshot.Attributes[index].Attributes, &attributes); err != nil {
			t.Fatal(err)
		}
		attributes["future_schema_metadata"] = true
		var err error
		snapshot.Attributes[index].Attributes, err = json.Marshal(attributes)
		if err != nil {
			t.Fatal(err)
		}
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := schemaFromBaseline(encoded)
	if err != nil {
		t.Fatalf("read the future baseline through this build's known attributes: %v", err)
	}
	current, err := Read(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := pmdoc.InstallWithBaseline(current, &baseline); err != nil {
		t.Fatalf("project the future baseline for this build: %v", err)
	}
	if schema := pmdoc.ServedSchema(); schema.StorageIdentity() != "" || !schema.MatchesStoredDigest("") {
		t.Fatal("the projected deployment schema lost its legacy trees or versions")
	}
	snapshot.Version = pmdoc.BuiltSchemaVersion()
	encoded, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := schemaFromBaseline(encoded); err == nil {
		t.Fatal("a baseline at this build's version accepted an unknown attribute")
	}
}

//nolint:paralleltest // it installs block schemas for the whole process.
func TestADeploymentThatNamesNoSchemaTrustsNothingStoredBeforeIt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	database := storetest.Open(t)
	if err := InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	if named := pmdoc.ServedSchema(); named.StorageIdentity() != "" || !named.MatchesStoredDigest("") {
		t.Fatal("the deployment schema cannot read legacy trees and versions")
	}
	if _, err := database.Pool.Exec(t.Context(), `update block_schema_baseline set snapshot = null`); err != nil {
		t.Fatal(err)
	}
	if err := InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	if unnamed := pmdoc.ServedSchema(); unnamed.StorageIdentity() != unnamed.Digest() || unnamed.MatchesStoredDigest("") || !unnamed.MatchesStoredDigest(unnamed.Digest()) {
		t.Fatalf("with no deployment schema the served one is stored as %q (digest %q) and claims an unnamed text: %v; want its digest, and its own texts alone",
			unnamed.StorageIdentity(), unnamed.Digest(), unnamed.MatchesStoredDigest(""))
	}
}
