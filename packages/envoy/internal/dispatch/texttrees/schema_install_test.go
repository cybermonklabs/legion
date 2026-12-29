package texttrees_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const schemaCallout = ":::callout{#c1}\nInside the callout.\n:::\n"

func installStoreSchema(t *testing.T, database *store.Store) {
	t.Helper()
	if err := schemanodes.InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatalf("install the database schema: %v", err)
	}
}

//nolint:paralleltest // it replaces the process's schema and display cache.
func TestADeploymentKeepsLegacyTreesAndLaterSchemasUseDistinctDurableKeys(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	database := storetest.Open(t)
	installStoreSchema(t, database)
	baseline := pmdoc.ServedSchema()
	if baseline.StorageIdentity() != "" {
		t.Fatal("the schema captured by deployment did not keep legacy keys")
	}
	table := texttrees.New(database.Pool)
	before := make(map[pmdoc.DisplayMode]json.RawMessage)
	for _, mode := range []pmdoc.DisplayMode{pmdoc.DisplayLatest, pmdoc.DisplayVersion, pmdoc.DisplayBody} {
		before[mode] = pmdoc.DisplayJSON(schemaCallout, mode)
		sum := pmdoc.TextSum(schemaCallout)
		if _, err := database.Pool.Exec(t.Context(), `insert into text_trees (sum, mode, version, tree)
			values ($1, $2, $3, $4) on conflict do nothing`, sum[:], int16(mode), pmdoc.DisplayTreeVersionNow(), []byte(before[mode])); err != nil {
			t.Fatalf("store pre-deployment mode %d: %v", mode, err)
		}
	}
	pmdoc.ForgetDisplayTreesForTest()
	installStoreSchema(t, database)
	for mode, want := range before {
		key := keyOf(schemaCallout, mode)
		stored, err := table.ReadKeys(t.Context(), []texttrees.Key{key})
		if err != nil || !bytes.Equal(stored[key], want) {
			t.Fatalf("after deployment mode %d lost its legacy tree: %s (%v)", mode, stored[key], err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update graph_nodes
		set attributes = (attributes - 'creatable_since') || jsonb_build_object('default', 'warning')
		where kind = 'attribute' and id = 'callout/kind' and state = 'live'`); err != nil {
		t.Fatal(err)
	}
	installStoreSchema(t, database)
	later := pmdoc.ServedSchema()
	if later.StorageIdentity() == "" || later.Digest() == baseline.Digest() {
		t.Fatal("a changed schema claimed the deployment's legacy identity")
	}
	for mode, stale := range before {
		key := keyOf(schemaCallout, mode)
		stored, err := table.ReadKeys(t.Context(), []texttrees.Key{key})
		if err != nil || len(stored) != 0 {
			t.Fatalf("mode %d read the previous schema's tree: %s (%v)", mode, stored[key], err)
		}
		want := pmdoc.DisplayJSON(schemaCallout, mode)
		if bytes.Equal(want, stale) || !bytes.Contains(want, []byte(`"kind":"warning"`)) {
			t.Fatalf("mode %d did not change under the installed schema: %s", mode, want)
		}
		if err := table.Store(t.Context(), mode, schemaCallout); err != nil {
			t.Fatal(err)
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
			t.Fatal(err)
		}
		pmdoc.ForgetDisplayTreesForTest()
		installStoreSchema(t, database)
		if pmdoc.ServedSchema().Digest() != later.Digest() || pmdoc.ServedSchema().StorageIdentity() != later.StorageIdentity() {
			t.Fatal("a second process or restart would assign another schema identity")
		}
		stored, err = texttrees.New(database.Pool).ReadKeys(context.Background(), []texttrees.Key{key})
		if err != nil || !bytes.Equal(stored[key], want) {
			t.Fatalf("mode %d was not found after a fresh install: %s (%v)", mode, stored[key], err)
		}
		control, err := table.ReadKeysUnder(t.Context(), baseline, []texttrees.Key{key})
		if err != nil || !bytes.Equal(control[key], stale) {
			t.Fatalf("negative control: legacy lookup did not return stale bytes: %s (%v)", control[key], err)
		}
		t.Logf("mode %d: current %s; legacy-key negative control %s", mode, stored[key], control[key])
	}
	var rows int
	legacySum, laterSum := pmdoc.TextSum(schemaCallout), later.DisplaySum(pmdoc.TextSum(schemaCallout))
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from text_trees where sum = any($1::bytea[])`,
		[][]byte{legacySum[:], laterSum[:]}).Scan(&rows); err != nil || rows != 6 {
		t.Fatalf("durable tree rows = %d (%v), want legacy and later rows in all three modes", rows, err)
	}
}

func TestAStoredTreeMustNameTheSchemaThatBuiltIt(t *testing.T) {
	t.Parallel()
	err := texttrees.New(storetest.Open(t).Pool).StoreModeTrees(t.Context(), []texttrees.ModeTree{{
		Key: keyOf("A tree with no provenance.", pmdoc.DisplayLatest), Tree: json.RawMessage(`{"type":"doc"}`),
	}})
	if err == nil {
		t.Fatal("storing a tree with no schema provenance succeeded")
	}
}
