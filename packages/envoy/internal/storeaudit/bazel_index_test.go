package storeaudit_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/siterecord"
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
)

func productionAttributionRequiresBazelPrerequisites(t *testing.T) {
	if want := os.Getenv("ENVOY_TEST_INDEX_ROUTE_CHILD"); want != "" {
		consumers := map[string]error{}
		_, consumers["attribution"] = attributor(t, "envoy-listener")
		for _, b := range builds {
			_, consumers[string(b)+" build identity"] = buildIdentity(t, "envoy-listener", b, os.Args[0])
		}
		for consumer, err := range consumers {
			if (err != nil) != (want == "refuse") {
				t.Errorf("production %s error = %v, expected %s", consumer, err, want)
			}
		}
		return
	}
	const target = modulePath + "/cmd/listener"
	list := register(t)
	index := &storesites.Index{Version: storesites.IndexVersion, Selection: storesites.AuditSelection(),
		Packages: []string{target}, Roots: []storesites.RootDescriptor{{Root: target, Packages: []string{target}}}}
	if err := index.Bind(moduleRoot, list, []string{"go.mod"}); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	absolute := filepath.Join(directory, "index.json")
	if err := storesites.WriteIndex(absolute, index); err != nil {
		t.Fatal(err)
	}
	generated := storesites.GeneratedMap{Version: storesites.GeneratedMapVersion, Root: target}
	data, err := json.Marshal(generated)
	if err != nil {
		t.Fatal(err)
	}
	unbound := filepath.Join(directory, "unbound.json")
	if err := os.WriteFile(unbound, data, 0o600); err != nil {
		t.Fatal(err)
	}
	inputs := storedInputs()
	inputs.IndexSHA256, err = audit.SHA256File(absolute)
	if err != nil {
		t.Fatal(err)
	}
	mapInput, err := audit.SHA256File(unbound)
	if err != nil {
		t.Fatal(err)
	}
	inputs.Roots = []audit.BuildRootInput{{Root: target, MapInputSHA256: mapInput, Original: inputs.Roots[0].Original, Tagged: inputs.Roots[0].Tagged}}
	bindNative(&inputs)
	generated.Prelink, err = audit.PrelinkIdentity(inputs)
	if err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(generated)
	if err != nil {
		t.Fatal(err)
	}
	mapFile := filepath.Join(directory, "map.json")
	if err := os.WriteFile(mapFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	mapHash, err := audit.SHA256File(mapFile)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binaryHash, err := audit.SHA256File(executable)
	if err != nil {
		t.Fatal(err)
	}
	manifest := &audit.BuildManifest{Version: audit.BuildManifestVersion, Prelink: generated.Prelink, Inputs: inputs,
		Roots: []audit.BuildRoot{{Root: target, MapSHA256: mapHash, OriginalSHA256: binaryHash, TaggedSHA256: binaryHash,
			OriginalArchives: nativeArchives(untagged), TaggedArchives: nativeArchives(storeaudit)}}}
	manifestFile := filepath.Join(directory, "manifest.json")
	if err := audit.WriteBuildManifest(manifestFile, manifest); err != nil {
		t.Fatal(err)
	}
	files := audit.AttributionFiles{Index: absolute, Map: mapFile, Manifest: manifestFile, Original: executable, Tagged: executable}
	if _, err := audit.LoadAttributor(files, moduleRoot, list, storesites.AuditSelection()); err != nil {
		t.Fatalf("bound explicit-file route fixture: %v", err)
	}
	t.Run("native importers bind their own build", func(t *testing.T) {
		nativeImportersBindTheirOwnBuild(t, files, func(files audit.AttributionFiles) error {
			_, err := audit.LoadAttributor(files, moduleRoot, list, storesites.AuditSelection())
			return err
		})
	})
	for _, b := range builds {
		t.Run("native importer identity "+string(b), func(t *testing.T) {
			nativeImportersBindTheirOwnBuild(t, files, func(files audit.AttributionFiles) error {
				_, err := verifyBuildIdentity(files, target, b, executable)
				return err
			})
		})
	}
	changed := t.TempDir()
	if err := os.WriteFile(filepath.Join(changed, "go.mod"), []byte("module changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := audit.LoadAttributor(files, changed, list, storesites.AuditSelection()); err == nil || !strings.Contains(err.Error(), "go.mod") {
		t.Fatalf("an index of other sources: %v", err)
	}
	if _, err := audit.NewAttributor(index, nil, manifest); err == nil {
		t.Fatal("a verified index without its generated map was accepted")
	}
	if _, err := audit.NewAttributor(index, &generated, nil); err == nil {
		t.Fatal("a verified index and map without their finished manifest were accepted")
	}
	runfiles := filepath.Join(directory, "runfiles")
	workspace := filepath.Join(runfiles, "_main")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, link := range []struct{ from, name string }{{absolute, "index.json"}, {mapFile, "map.json"}, {manifestFile, "manifest.json"}, {executable, "envoy-listener"}} {
		if err := os.Symlink(link.from, filepath.Join(workspace, link.name)); err != nil {
			t.Fatal(err)
		}
	}
	rebound, err := audit.ReadBuildManifest(manifestFile)
	if err != nil {
		t.Fatal(err)
	}
	leaveOutTaggedImporter(t, rebound)
	if err := audit.WriteBuildManifest(filepath.Join(workspace, "rebound.json"), rebound); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal([]map[string]any{{"command": "envoy-listener", "binaries": []map[string]any{
		{"flags": []string{}, "path": "_main/envoy-listener"},
		{"flags": []string{"-tags", "storeaudit"}, "path": "_main/envoy-listener"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, source, workspace, index, maps, manifest, binaries, want string
	}{
		{"direct go external index", "", "", absolute, mapFile, manifestFile, string(encoded), "refuse"},
		{"absolute index in Bazel", runfiles, "_main", absolute, "_main/map.json", "_main/manifest.json", string(encoded), "refuse"},
		{"index outside runfiles", runfiles, "_main", "../index.json", "_main/map.json", "_main/manifest.json", string(encoded), "refuse"},
		{"no prebuilt binaries", runfiles, "_main", "_main/index.json", "_main/map.json", "_main/manifest.json", "", "refuse"},
		{"no map", runfiles, "_main", "_main/index.json", "", "_main/manifest.json", string(encoded), "refuse"},
		{"no manifest", runfiles, "_main", "_main/index.json", "_main/map.json", "", string(encoded), "refuse"},
		{"map outside runfiles", runfiles, "_main", "_main/index.json", mapFile, "_main/manifest.json", string(encoded), "refuse"},
		{"two maps of one root", runfiles, "_main", "_main/index.json", "_main/map.json _main/map.json", "_main/manifest.json", string(encoded), "refuse"},
		{"rebound manifest omits tagged importer", runfiles, "_main", "_main/index.json", "_main/map.json", "_main/rebound.json", string(encoded), "refuse"},
		{"declared symlink runfiles", runfiles, "_main", "_main/index.json", "_main/map.json", "_main/manifest.json", string(encoded), "accept"},
	} {
		t.Run(row.name, func(t *testing.T) {
			command := exec.Command(executable, "-test.run=^TestTheAuditRequiresObservedRequestsAndCompleteRuns$/^production_Bazel_prerequisites$", "-test.count=1")
			for _, value := range os.Environ() {
				name, _, _ := strings.Cut(value, "=")
				if !slices.Contains([]string{"TEST_SRCDIR", "TEST_WORKSPACE", "ENVOY_STOREAUDIT_INDEX", "ENVOY_STOREAUDIT_MAPS", "ENVOY_STOREAUDIT_MANIFEST", "ENVOY_TEST_BINARIES", "ENVOY_TEST_INDEX_ROUTE_CHILD"}, name) {
					command.Env = append(command.Env, value)
				}
			}
			command.Env = append(command.Env, "ENVOY_TEST_INDEX_ROUTE_CHILD="+row.want, "TEST_SRCDIR="+row.source, "TEST_WORKSPACE="+row.workspace,
				"ENVOY_STOREAUDIT_INDEX="+row.index, "ENVOY_STOREAUDIT_MAPS="+row.maps, "ENVOY_STOREAUDIT_MANIFEST="+row.manifest, "ENVOY_TEST_BINARIES="+row.binaries)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("production route: %v\n%s", err, output)
			}
		})
	}
}

func recorderSequenceKeepsLastEvidence(t *testing.T) {
	initial := &siterecord.Evidence{Version: siterecord.EvidenceVersion, Root: "root", Prelink: "build", Native: 3, Segment: 4, Application: 5, Attempt: 6, Connection: 7, Valid: true}
	updated := *initial
	updated.Publication = &siterecord.Publication{ID: 8, Attempt: 6, Native: 9, Segment: 10, Application: 5, Subject: "$JS.API.STREAM.INFO.S", Method: "PublishMsg", Connection: 7, Matched: true}
	candidate := siteRecord{ID: 1, Event: "candidate", Subject: updated.Publication.Subject, Store: "S", Verb: "INFO", Evidence: initial}
	confirmed := siteRecord{ID: 1, Event: "confirmed"}
	evidence := siteRecord{ID: 1, Event: "evidence", Evidence: &updated}
	for _, events := range [][]siteRecord{{candidate, evidence, confirmed}, {candidate, confirmed, evidence}} {
		records, problems := resolveRecords(events)
		if len(problems) != 0 || len(records) != 1 || records[0].Evidence.Publication == nil || !records[0].Evidence.Publication.Matched {
			t.Fatalf("last evidence not retained: records %+v, problems %v", records, problems)
		}
	}
	t.Run("later refusal wins", func(t *testing.T) {
		refused := updated
		publication := *updated.Publication
		publication.Matched, publication.Refusal = false, "ambiguous_raw_activation"
		refused.Publication = &publication
		records, problems := resolveRecords([]siteRecord{candidate, confirmed, evidence, {ID: 1, Event: "evidence", Evidence: &refused}})
		if len(problems) != 0 || len(records) != 1 || records[0].Evidence.Publication.Matched || records[0].Evidence.Publication.Refusal != "ambiguous_raw_activation" {
			t.Fatalf("later refusal lost: records %+v, problems %v", records, problems)
		}
	})
	t.Run("conflicting build invalidates candidate", func(t *testing.T) {
		conflict := updated
		conflict.Root = "other"
		records, problems := resolveRecords([]siteRecord{candidate, confirmed, {ID: 1, Event: "evidence", Evidence: &conflict}})
		if len(problems) != 1 || len(records) != 0 {
			t.Fatalf("conflicting build accepted: records %+v, problems %v", records, problems)
		}
	})
	t.Run("legacy panic invalidates the whole file", func(t *testing.T) {
		for _, events := range [][]siteRecord{{candidate, confirmed, evidence, {Event: "legacy_nil_panic"}}, {{Event: "legacy_nil_panic"}, candidate, confirmed, evidence}} {
			records, problems := resolveRecords(events)
			if len(problems) != 1 || len(records) != 0 {
				t.Fatalf("legacy panic retained records %+v, problems %v", records, problems)
			}
		}
	})
	t.Run("legacy panic of one start voids the run", func(t *testing.T) {
		files := [][]siteRecord{{candidate, evidence, confirmed}, {{Event: "legacy_nil_panic"}}}
		reached, unlisted := attribute(t, storesites.List{}, storesites.Process{Command: []string{"envoy-listener"}}, files)
		if len(reached) != 0 || len(unlisted) != 0 {
			t.Fatalf("a run with a legacy panic reached %v, unlisted %v", reached, unlisted)
		}
	})
}
