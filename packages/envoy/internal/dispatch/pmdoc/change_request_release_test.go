package pmdoc

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

const (
	defectTask = ":::plan_task{#fix fixes_defect=\"13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c\"}\nFix the defect.\n:::\n"
	roleTask   = ":::plan_task{#build role=\"builder\"}\nBuild it.\n:::\n"
)

func TestThisBuildReadsTheDefectReferenceAndTaskFormBeforeCreatingThem(t *testing.T) {
	t.Parallel()
	if version, creatable := SchemaVersion(), SchemaCreatable(); version != 26 || creatable != 26 {
		t.Errorf("this build serves schema version %d, creatable %d, want 26, 26", version, creatable)
	}
	for _, row := range []struct {
		document string
		version  int
	}{
		{defectTask, 24},
		{roleTask, 25},
	} {
		tree, err := Parse(row.document)
		if err != nil {
			t.Fatalf("read an existing task %q: %v", row.document, err)
		}
		if version := DocumentSince(tree); version != row.version {
			t.Errorf("a task %q declares schema version %d, want %d", row.document, version, row.version)
		}
		if _, err := ParseForWrite(row.document, nil); !errors.Is(err, ErrSchema) {
			t.Errorf("create a task %q: got %v, want schema refusal", row.document, err)
		}
	}
	for name, want := range map[string]BlockElementVersions{
		"fixes_defect": {Since: 24, CreatableSince: 27},
		"role":         {Since: 25, CreatableSince: 27},
		"agent":        {Since: 25, CreatableSince: 27},
		"model":        {Since: 25, CreatableSince: 27},
		"attests":      {Since: 20, CreatableSince: 27},
		"pull_request": {Since: 20, CreatableSince: 27},
		"workspace":    {Since: 22, CreatableSince: 27},
	} {
		versions, declared := Element{Kind: AttributeElement, Block: "plan_task", Name: name}.Versions()
		if !declared || versions != want {
			t.Errorf("plan_task.%s has versions %+v (declared %v), want %+v", name, versions, declared, want)
		}
	}
	const change = ":::conclusion{#outcome difference=\"check_wrong\"}\nThe expected output was wrong.\n:::\n"
	if _, err := Parse(change); err != nil {
		t.Fatalf("read a stored conclusion: %v", err)
	}
	if _, err := ParseForWrite(change, nil); !errors.Is(err, ErrSchema) {
		t.Errorf("create a staged conclusion: got %v, want schema refusal", err)
	}
	const task = ":::plan_task{#build pull_request=\"acme/widgets#41\"}\nBuild it.\n:::\n"
	if _, err := Parse(task); err != nil {
		t.Fatalf("read a task with a pull request: %v", err)
	}
	if _, err := ParseForWrite(task, nil); !errors.Is(err, ErrSchema) {
		t.Errorf("create the staged pull-request attribute: got %v, want schema refusal", err)
	}
}

//nolint:paralleltest // Earlier and later writers install their manifest in this test process.
func TestAWriterCreatesEachStagedTaskAttributeOnlyAtVersion27(t *testing.T) {
	for _, version := range []int{25, 26, 27} {
		t.Run(fmt.Sprintf("schema_%d", version), func(t *testing.T) {
			if version != BuiltSchemaVersion() {
				raw, err := ManifestAsOfForTest(version)
				if err != nil {
					t.Fatal(err)
				}
				restore, err := UseManifestForTest(raw)
				if err != nil {
					t.Fatal(err)
				}
				defer restore()
			}
			if got := SchemaVersion(); got != version {
				t.Fatalf("writer schema is %d, want %d", got, version)
			}
			for _, field := range []struct {
				name, value string
				since       int
			}{
				{"attests", "dispatch://ACME-1/artifact/plan-md#b-build", 20},
				{"fixes_defect", "13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c", 24},
				{"role", "builder", 25},
				{"agent", "builder", 25},
				{"model", "sonnet", 25},
			} {
				t.Run(field.name, func(t *testing.T) {
					markdown := fmt.Sprintf(":::plan_task{#task %s=%q}\nDo it.\n:::\n", field.name, field.value)
					tree, err := Parse(markdown)
					if err != nil || DocumentSince(tree) != field.since {
						t.Fatalf("read %s in schema %d: since %d, error %v; want %d", field.name, version, DocumentSince(tree), err, field.since)
					}
					written, err := ParseForWrite(markdown, nil)
					if version < 27 {
						if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), field.name) {
							t.Errorf("create %s in schema %d: got %v, want a schema refusal naming the attribute", field.name, version, err)
						}
						return
					}
					if err != nil || DocumentSince(written) != field.since {
						t.Errorf("create %s in schema %d: since %d, error %v; want %d", field.name, version, DocumentSince(written), err, field.since)
					}
				})
			}
		})
	}
}

// earlierManifest is blocks.json of a build that may serve this store beside this one, or after a
// rollback, read as a fixture whose git blob id the test checks.
type earlierManifest struct {
	name, path, blob string
	version          int
	// document holds an element this build reads and that build does not know.
	document string
}

var earlierManifests = []earlierManifest{
	{
		// The newest released Dispatch, legion-envoy-v49.2.2 (also origin/main's on 2026-12-28).
		name: "released legion-envoy-v49.2.2", path: "testdata/released-blocks-legion-envoy-v49.2.2.json",
		blob: "fdee190cead8bc0c5f2306700f20905b3203d323", version: 23, document: defectTask,
	},
	{
		// #13831's build (INFRA-3570 del-4), wip/infra-3570-del4-fixesdefect-95f6cea9, whose
		// fixes_defect has since 24 and creatable_since 25.
		name: "#13831's build", path: "testdata/blocks-13831-version-24.json",
		blob: "37740566e432cdae8c2c7d06436008fb7ce9113d", version: 24, document: roleTask,
	},
}

func (m earlierManifest) read(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(m.path)
	if err != nil {
		t.Fatalf("read %s's manifest: %v", m.name, err)
	}
	sum := sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(raw))), raw...))
	if blob := hex.EncodeToString(sum[:]); blob != m.blob {
		t.Fatalf("%s is git blob %s, want %s's %s", m.path, blob, m.name, m.blob)
	}
	return raw
}

// TestAServerOfAnEarlierVersionRefusesADocumentHoldingAFieldItDoesNotKnow holds the contract of
// since: a document declares DocumentSince, the highest since of the elements it holds, and a
// server admits a declared version at or below its own as one it knows whole (AdmitDeclared), so
// it serves the page writable. Each element's since must therefore be no lower than the first
// schema version that knows it. Where it is lower, a server of that version admits a document
// holding the element as fully known, and one write there drops the element.
func TestAServerOfAnEarlierVersionRefusesADocumentHoldingAFieldItDoesNotKnow(t *testing.T) {
	for _, earlier := range earlierManifests {
		raw := earlier.read(t)
		compiled, err := compileManifest(raw)
		if err != nil {
			t.Fatalf("compile %s's manifest: %v", earlier.name, err)
		}
		if compiled.schema.Version != earlier.version {
			t.Fatalf("%s's manifest is version %d, want %d", earlier.name, compiled.schema.Version, earlier.version)
		}
		for element, versions := range embedded.versions {
			if versions.Since > earlier.version {
				continue
			}
			known, declared := compiled.versions[element]
			switch {
			case !declared:
				t.Errorf("%s has since %d, but %s (schema version %d) does not know it: that server admits a document holding it as fully known and a write there drops it",
					element, versions.Since, earlier.name, earlier.version)
			case known.Since != versions.Since:
				t.Errorf("%s has since %d, and %s (schema version %d) gives it since %d", element, versions.Since, earlier.name, earlier.version, known.Since)
			}
		}

		// The same contract on one document, as that server reads it.
		tree, err := Parse(earlier.document)
		if err != nil {
			t.Fatalf("read %q: %v", earlier.document, err)
		}
		declared := DocumentSince(tree)
		restore, err := UseManifestForTest(raw)
		if err != nil {
			t.Fatalf("install %s's manifest: %v", earlier.name, err)
		}
		err = AdmitDeclared(declared, earlier.document)
		restore()
		if !errors.Is(err, ErrSchema) || !errors.Is(err, ErrUnknownElement) {
			t.Errorf("%s (schema version %d) admits %q, which declares schema version %d, as fully known (got %v); it serves the page writable and a write drops the field",
				earlier.name, earlier.version, earlier.document, declared, err)
		}
	}
}
