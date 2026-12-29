package pmdoc

import (
	"errors"
	"testing"
)

const (
	defectTask = ":::plan_task{#fix fixes_defect=\"13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c\"}\nFix the defect.\n:::\n"
	roleTask   = ":::plan_task{#build role=\"builder\"}\nBuild it.\n:::\n"
)

// TestThisBuildCreatesTheDefectReferenceAndTheTaskForm pins what this build of schema version 25
// does with plan_task.fixes_defect, read from 24 and created from 25, and with role, agent and
// model, read and created from 25: version 24 (#13831's build) does not know those three
// (TestAServerOfAnEarlierVersionRefusesADocumentHoldingAFieldItDoesNotKnow), so creating them
// makes this build's SchemaCreatable 25.
func TestThisBuildCreatesTheDefectReferenceAndTheTaskForm(t *testing.T) {
	t.Parallel()
	if version, creatable := SchemaVersion(), SchemaCreatable(); version != 25 || creatable != 25 {
		t.Errorf("this build serves schema version %d, creatable %d, want 25, 25", version, creatable)
	}
	written, err := ParseForWrite(defectTask, nil)
	if err != nil {
		t.Errorf("write a task with a defect reference: %v", err)
	} else if version := DocumentSince(written); version != 24 {
		t.Errorf("a task with a defect reference declares schema version %d, want 24", version)
	}
	if written, err := ParseForWrite(roleTask, nil); err != nil {
		t.Errorf("write a task with a role: %v", err)
	} else if version := DocumentSince(written); version != 25 {
		t.Errorf("a task with a role declares schema version %d, want 25", version)
	}
	for name, want := range map[string]BlockElementVersions{
		"fixes_defect": {Since: 24, CreatableSince: 25},
		"role":         {Since: 25, CreatableSince: 25},
		"agent":        {Since: 25, CreatableSince: 25},
		"model":        {Since: 25, CreatableSince: 25},
		"attests":      {Since: 20, CreatableSince: 25},
		"pull_request": {Since: 20, CreatableSince: 26},
		"workspace":    {Since: 22, CreatableSince: 26},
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
<<<<<<< 7e88b86073e3345cd42889689480e4c545a67dc1
=======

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
>>>>>>> d13d4984341f11b79e952beb5146c1363e478625
