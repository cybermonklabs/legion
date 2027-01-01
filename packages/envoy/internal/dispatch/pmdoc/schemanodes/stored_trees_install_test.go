//go:build testhooks

package schemanodes

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

const schemaCallout = ":::callout{#c1}\nInside the callout.\n:::\n"

const laterSchemaStatement = `update graph_nodes
	set attributes = (attributes - 'creatable_since') || jsonb_build_object('default', 'warning')
	where kind = 'attribute' and id = 'callout/kind' and state = 'live'`

var treeModes = []pmdoc.DisplayMode{pmdoc.DisplayLatest, pmdoc.DisplayVersion, pmdoc.DisplayBody}

func treeKey(text string, mode pmdoc.DisplayMode) texttrees.Key {
	return texttrees.Key{Sum: pmdoc.TextSum(text), Mode: mode}
}

func installStoreSchema(t *testing.T, database *store.Store) {
	t.Helper()
	if err := InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatalf("install the database schema: %v", err)
	}
}

const (
	treesProcessEnv  = "TEXTTREES_TEST_SCHEMA_PROCESS"
	treesProcessLine = "texttrees schema process report: "
)

type treesProcessMarker struct {
	Database string   `json:"database"`
	Texts    []string `json:"texts"`
	Store    bool     `json:"store"`
}

// treesProcessReport carries trees as bytes, which JSON writes in base64, so no re-encoding of
// the report changes a stored tree it compares.
type treesProcessReport struct {
	PID          int                                     `json:"pid"`
	Digest       string                                  `json:"digest"`
	Identity     string                                  `json:"identity"`
	QualifiedSum string                                  `json:"qualified_sum"`
	Before       map[string]map[pmdoc.DisplayMode][]byte `json:"before"`
	After        map[string]map[pmdoc.DisplayMode][]byte `json:"after"`
}

func readEveryMode(t *testing.T, table texttrees.Table, texts []string) map[string]map[pmdoc.DisplayMode][]byte {
	t.Helper()
	keys := make([]texttrees.Key, 0, len(texts)*len(treeModes))
	for _, text := range texts {
		for _, mode := range treeModes {
			keys = append(keys, treeKey(text, mode))
		}
	}
	stored, err := table.ReadKeys(t.Context(), keys)
	if err != nil {
		t.Fatalf("read the stored trees: %v", err)
	}
	found := make(map[string]map[pmdoc.DisplayMode][]byte, len(texts))
	for _, text := range texts {
		found[text] = map[pmdoc.DisplayMode][]byte{}
		for _, mode := range treeModes {
			if tree, ok := stored[treeKey(text, mode)]; ok {
				found[text][mode] = tree
			}
		}
	}
	return found
}

// serveTreesProcess is the second process's run: it opens the parent's database with no
// migration, installs the database's schema as a boot does, reads every mode of each text, and
// stores their trees where the marker asks, then reads them again.
func serveTreesProcess(t *testing.T, encoded string) {
	var marker treesProcessMarker
	if err := json.Unmarshal([]byte(encoded), &marker); err != nil {
		t.Fatalf("decode %s: %v", treesProcessEnv, err)
	}
	database, err := store.Open(t.Context(), marker.Database)
	if err != nil {
		t.Fatalf("open the parent's database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	installStoreSchema(t, database)
	schema := pmdoc.ServedSchema()
	table := texttrees.New(database.Pool)
	qualified := schema.DisplaySum(pmdoc.TextSum(schemaCallout))
	report := treesProcessReport{
		PID: os.Getpid(), Digest: schema.Digest(), Identity: schema.StorageIdentity(),
		QualifiedSum: hex.EncodeToString(qualified[:]), Before: readEveryMode(t, table, marker.Texts),
	}
	if marker.Store {
		for _, mode := range treeModes {
			if err := table.Store(t.Context(), mode, marker.Texts...); err != nil {
				t.Fatalf("store mode %d: %v", mode, err)
			}
		}
		report.After = readEveryMode(t, table, marker.Texts)
	}
	line, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("encode the report: %v", err)
	}
	if _, err := fmt.Fprintln(os.Stdout, treesProcessLine+string(line)); err != nil {
		t.Fatalf("write the report for the parent: %v", err)
	}
}

// runTreesProcess starts a copy of this test binary that runs this test alone with the marker
// (docs/testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md) and answers its report.
func runTreesProcess(t *testing.T, database *store.Store, storeTrees bool, texts ...string) treesProcessReport {
	t.Helper()
	encoded, err := json.Marshal(treesProcessMarker{Database: database.Pool.Config().ConnString(), Texts: texts, Store: storeTrees})
	if err != nil {
		t.Fatalf("encode the second process's marker: %v", err)
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], time.Minute, "^"+t.Name()+"$",
		"TEST_TOTAL_SHARDS=", treesProcessEnv+"="+string(encoded))
	if err != nil {
		t.Fatalf("the second process failed (%v):\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	for line := range strings.Lines(stdout) {
		if body, ok := strings.CutPrefix(strings.TrimSpace(line), treesProcessLine); ok {
			var report treesProcessReport
			if err := json.Unmarshal([]byte(body), &report); err != nil {
				t.Fatalf("decode the second process's report: %v", err)
			}
			if report.PID == os.Getpid() {
				t.Fatalf("the report came from this process (%d), not a second one", report.PID)
			}
			return report
		}
	}
	t.Fatalf("the second process wrote no report:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	return treesProcessReport{}
}

// Separate processes on one database: a process that boots on the deployment's schema reads the
// trees stored before it in every mode, byte for byte. After an install, a process that boots
// on the later schema finds none of them and stores its own, and a restart of that schema finds
// those under the same identity. The parent stays on the deployment's schema, as an older process
// serving through the roll, and the trees it stores then under the legacy keys reach no later
// process. The parent's legacy lookup still answers the stale trees, so their absence is the key's
// doing.
//
//nolint:paralleltest // it replaces the process's schema and display cache.
func TestSeparateProcessesKeepTheDeploymentsTreesAndNoLaterSchemaReadsAStaleOne(t *testing.T) {
	if encoded := os.Getenv(treesProcessEnv); encoded != "" {
		serveTreesProcess(t, encoded)
		return
	}
	const rollText = ":::callout{#c2}\nStored by the older process during the roll.\n:::\n"
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	database := storetest.Open(t)
	installStoreSchema(t, database)
	baseline := pmdoc.ServedSchema()
	if baseline.StorageIdentity() != "" {
		t.Fatal("the schema the deployment captured does not keep the legacy keys")
	}
	legacy := map[pmdoc.DisplayMode][]byte{}
	for _, mode := range treeModes {
		legacy[mode] = pmdoc.DisplayJSONWithout(schemaCallout, mode, nil)
		sum := pmdoc.TextSum(schemaCallout)
		if _, err := database.Pool.Exec(t.Context(), `insert into text_trees (sum, mode, version, tree)
			values ($1, $2, $3, $4)`, sum[:], int16(mode), pmdoc.DisplayTreeVersionNow(), legacy[mode]); err != nil {
			t.Fatalf("store the pre-deployment tree of mode %d: %v", mode, err)
		}
	}

	deployed := runTreesProcess(t, database, false, schemaCallout)
	if deployed.Digest != baseline.Digest() || deployed.Identity != "" {
		t.Fatalf("a process booting on the deployment's schema took digest %s and identity %q, want %s and the legacy keys",
			deployed.Digest, deployed.Identity, baseline.Digest())
	}
	for _, mode := range treeModes {
		if got := deployed.Before[schemaCallout][mode]; !bytes.Equal(got, legacy[mode]) {
			t.Errorf("mode %d: process %d read %s, want the pre-deployment tree %s", mode, deployed.PID, got, legacy[mode])
		}
	}

	if _, err := database.Pool.Exec(t.Context(), laterSchemaStatement); err != nil {
		t.Fatalf("install the later schema in the database: %v", err)
	}
	later := runTreesProcess(t, database, true, schemaCallout)
	if later.Identity == "" || later.Digest == baseline.Digest() || later.Identity != later.Digest {
		t.Fatalf("a process booting on the later schema took digest %s and identity %q", later.Digest, later.Identity)
	}
	if stale := later.Before[schemaCallout]; len(stale) != 0 {
		t.Fatalf("process %d on the later schema read the deployment's trees: %v", later.PID, stale)
	}
	for _, mode := range treeModes {
		stored := later.After[schemaCallout][mode]
		if !bytes.Contains(stored, []byte(`"kind":"warning"`)) || bytes.Equal(stored, legacy[mode]) {
			t.Fatalf("mode %d: process %d stored %s under the later schema", mode, later.PID, stored)
		}
	}

	table := texttrees.New(database.Pool)
	if pmdoc.ServedSchema() != baseline {
		t.Fatal("the parent left the deployment's schema, so it no longer acts as the older process")
	}
	for _, mode := range treeModes {
		if err := table.Store(t.Context(), mode, rollText); err != nil {
			t.Fatalf("the older process stores mode %d: %v", mode, err)
		}
	}
	restarted := runTreesProcess(t, database, false, schemaCallout, rollText)
	if restarted.Digest != later.Digest || restarted.Identity != later.Identity || restarted.QualifiedSum != later.QualifiedSum {
		t.Fatalf("a restart on the later schema took digest %s, identity %q and key %s; the first process took %s, %q and %s",
			restarted.Digest, restarted.Identity, restarted.QualifiedSum, later.Digest, later.Identity, later.QualifiedSum)
	}
	for _, mode := range treeModes {
		if got, want := restarted.Before[schemaCallout][mode], later.After[schemaCallout][mode]; !bytes.Equal(got, want) {
			t.Errorf("mode %d: process %d read %s, want what process %d stored, %s", mode, restarted.PID, got, later.PID, want)
		}
	}
	if rolled := restarted.Before[rollText]; len(rolled) != 0 {
		t.Errorf("process %d on the later schema read the older process's legacy trees: %v", restarted.PID, rolled)
	}

	control := readEveryMode(t, table, []string{schemaCallout, rollText})
	for _, mode := range treeModes {
		if got := control[schemaCallout][mode]; !bytes.Equal(got, legacy[mode]) || bytes.Equal(got, later.After[schemaCallout][mode]) {
			t.Errorf("negative control, mode %d: the legacy key answers %s, want the stale %s", mode, got, legacy[mode])
		}
		if len(control[rollText][mode]) == 0 {
			t.Errorf("negative control, mode %d: the older process's tree is not under the legacy key", mode)
		}
		t.Logf("mode %d: deployment %s; later %s; legacy-key control %s", mode, deployed.Before[schemaCallout][mode],
			restarted.Before[schemaCallout][mode], control[schemaCallout][mode])
	}
	laterSum, err := hex.DecodeString(later.QualifiedSum)
	if err != nil {
		t.Fatalf("decode the later key: %v", err)
	}
	legacySum, rollSum := pmdoc.TextSum(schemaCallout), pmdoc.TextSum(rollText)
	var legacyRows, laterRows, rollRows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where sum = $1), count(*) filter (where sum = $2),
		count(*) filter (where sum = $3) from text_trees`, legacySum[:], laterSum, rollSum[:]).Scan(&legacyRows, &laterRows, &rollRows); err != nil {
		t.Fatal(err)
	}
	if legacyRows != len(treeModes) || laterRows != len(treeModes) || rollRows != len(treeModes) {
		t.Errorf("durable rows: %d legacy, %d later, %d of the older process; want %d of each",
			legacyRows, laterRows, rollRows, len(treeModes))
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
		before[mode] = pmdoc.DisplayJSONWithout(schemaCallout, mode, nil)
		sum := pmdoc.TextSum(schemaCallout)
		if _, err := database.Pool.Exec(t.Context(), `insert into text_trees (sum, mode, version, tree)
			values ($1, $2, $3, $4) on conflict do nothing`, sum[:], int16(mode), pmdoc.DisplayTreeVersionNow(), []byte(before[mode])); err != nil {
			t.Fatalf("store pre-deployment mode %d: %v", mode, err)
		}
	}
	pmdoc.ForgetDisplayTreesForTest()
	installStoreSchema(t, database)
	for mode, want := range before {
		key := treeKey(schemaCallout, mode)
		stored, err := table.ReadKeys(t.Context(), []texttrees.Key{key})
		if err != nil || !bytes.Equal(stored[key], want) {
			t.Fatalf("after deployment mode %d lost its legacy tree: %s (%v)", mode, stored[key], err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), laterSchemaStatement); err != nil {
		t.Fatal(err)
	}
	installStoreSchema(t, database)
	later := pmdoc.ServedSchema()
	if later.StorageIdentity() == "" || later.Digest() == baseline.Digest() {
		t.Fatal("a changed schema claimed the deployment's legacy identity")
	}
	for mode, stale := range before {
		key := treeKey(schemaCallout, mode)
		stored, err := table.ReadKeys(t.Context(), []texttrees.Key{key})
		if err != nil || len(stored) != 0 {
			t.Fatalf("mode %d read the previous schema's tree: %s (%v)", mode, stored[key], err)
		}
		want := pmdoc.DisplayJSONWithout(schemaCallout, mode, nil)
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
		Key: treeKey("A tree with no provenance.", pmdoc.DisplayLatest), Tree: json.RawMessage(`{"type":"doc"}`),
	}})
	if err == nil {
		t.Fatal("storing a tree with no schema provenance succeeded")
	}
}

//nolint:paralleltest // it replaces the process's schema and display cache.
func TestATreeStoredAfterAnInstallIsKeptUnderTheSchemaThatMadeIt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	table, key := texttrees.New(storetest.Open(t).Pool), treeKey(schemaCallout, pmdoc.DisplayLatest)
	made := texttrees.ModeTree{Key: key, Schema: pmdoc.ServedSchema(), Tree: pmdoc.DisplayJSONUnder(pmdoc.ServedSchema(), key.Sum, schemaCallout, key.Mode)}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	if err := table.StoreModeTrees(t.Context(), []texttrees.ModeTree{made}); err != nil {
		t.Fatal(err)
	}
	if stored, err := table.ReadKeys(t.Context(), []texttrees.Key{key}); err != nil || len(stored) != 0 {
		t.Errorf("a read under the installed schema answers %s, %v; want no tree", stored[key], err)
	}
	if stored, err := table.ReadKeysUnder(t.Context(), made.Schema, []texttrees.Key{key}); err != nil || !bytes.Equal(stored[key], made.Tree) {
		t.Errorf("a read under the schema that made the tree answers %s, %v; want %s", stored[key], err, made.Tree)
	}
}

//nolint:paralleltest // it replaces the process's schema and display cache.
func TestWhereTheDeploymentNamesNoSchemaTheTreesOfAnOlderBuildAreNotRead(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `update block_schema_baseline set snapshot = null`); err != nil {
		t.Fatal(err)
	}
	installStoreSchema(t, database)
	table, key, sum := texttrees.New(database.Pool), treeKey(schemaCallout, pmdoc.DisplayLatest), pmdoc.TextSum(schemaCallout)
	older := []byte(`{"type":"doc"}`)
	if _, err := database.Pool.Exec(t.Context(), `insert into text_trees (sum, mode, version, tree) values ($1, $2, $3, $4)`,
		sum[:], int16(key.Mode), pmdoc.DisplayTreeVersionNow(), older); err != nil {
		t.Fatalf("store the older build's tree: %v", err)
	}
	if stored, err := table.ReadKeys(t.Context(), []texttrees.Key{key}); err != nil || len(stored) != 0 {
		t.Errorf("beside an older build the text reads %s, %v; want no tree", stored[key], err)
	}
	if err := table.Store(t.Context(), key.Mode, schemaCallout); err != nil {
		t.Fatal(err)
	}
	want := pmdoc.DisplayJSONWithout(schemaCallout, key.Mode, nil)
	if stored, err := table.ReadKeys(t.Context(), []texttrees.Key{key}); err != nil || !bytes.Equal(stored[key], want) {
		t.Errorf("once this build stored the text it reads %s, %v; want %s", stored[key], err, want)
	}
	var kept []byte
	if err := database.Pool.QueryRow(t.Context(), `select tree from text_trees where sum = $1`, sum[:]).Scan(&kept); err != nil || !bytes.Equal(kept, older) {
		t.Errorf("the older build's own tree is %s, %v; want %s", kept, err, older)
	}
}
