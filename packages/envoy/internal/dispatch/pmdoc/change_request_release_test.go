package pmdoc

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"testing"
)

const defectTask = ":::plan_task{#fix fixes_defect=\"13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c\"}\nFix the defect.\n:::\n"

// TestThisBuildReadsTheDefectReferenceAndKeepsItStaged pins what this build does with
// plan_task.fixes_defect: it reads a stored one and refuses to create one. Released version 23 does
// not know the field (TestAReleasedServerRefusesADocumentHoldingAFieldItDoesNotKnow), so this build
// reads it from 24, and creating it here would raise SchemaCreatable to 24. This build creates no
// element whose since is above 18, so its SchemaCreatable is 18, as released version 23's is.
func TestThisBuildReadsTheDefectReferenceAndKeepsItStaged(t *testing.T) {
	t.Parallel()
	if version, creatable := SchemaVersion(), SchemaCreatable(); version != 24 || creatable != 18 {
		t.Errorf("this build serves schema version %d, creatable %d, want 24, 18", version, creatable)
	}
	stored, err := Parse(defectTask)
	if err != nil {
		t.Fatalf("read a stored task with a defect reference: %v", err)
	}
	if version := DocumentSince(stored); version != 24 {
		t.Errorf("a task with a defect reference declares schema version %d, want 24", version)
	}
	if _, err := ParseForWrite(defectTask, nil); !errors.Is(err, ErrSchema) {
		t.Errorf("create a defect reference: got %v, want schema refusal", err)
	}
	if _, err := ParseForWrite(defectTask, stored); err != nil {
		t.Errorf("write again a document that already holds the defect reference: %v", err)
	}
	for name, want := range map[string]int{"fixes_defect": 25, "pull_request": 25, "attests": 25, "workspace": 25} {
		versions, declared := Element{Kind: AttributeElement, Block: "plan_task", Name: name}.Versions()
		if !declared || versions.CreatableSince != want {
			t.Errorf("plan_task.%s is creatable from %+v (declared %v), want %d", name, versions, declared, want)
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

// releasedManifest is blocks.json of the newest released Dispatch, legion-envoy-v49.2.2: schema
// version 23, git blob fdee190cead8bc0c5f2306700f20905b3203d323, also origin/main's on 2026-12-28.
// A server of that release may serve this store after a rollback, or beside this
// build while it rolls out.
const (
	releasedManifestPath = "testdata/released-blocks-legion-envoy-v49.2.2.json"
	releasedManifestBlob = "fdee190cead8bc0c5f2306700f20905b3203d323"
)

func readReleasedManifest(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(releasedManifestPath)
	if err != nil {
		t.Fatalf("read the released manifest: %v", err)
	}
	sum := sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(raw))), raw...))
	if blob := hex.EncodeToString(sum[:]); blob != releasedManifestBlob {
		t.Fatalf("%s is git blob %s, want legion-envoy-v49.2.2's %s", releasedManifestPath, blob, releasedManifestBlob)
	}
	return raw
}

// TestAReleasedServerRefusesADocumentHoldingAFieldItDoesNotKnow holds the contract of since: a
// document declares DocumentSince, the highest since of the elements it holds, and a server admits a
// declared version at or below its own as one it knows whole (AdmitDeclared), so it serves the page
// writable. Each element's since must therefore be no lower than the first schema version that
// knows it. Where it is lower, a server of the released version admits a document holding the
// element as fully known, and one write there drops the element.
func TestAReleasedServerRefusesADocumentHoldingAFieldItDoesNotKnow(t *testing.T) {
	raw := readReleasedManifest(t)
	released, err := compileManifest(raw)
	if err != nil {
		t.Fatalf("compile the released manifest: %v", err)
	}
	releasedVersion := released.schema.Version
	if releasedVersion != 23 {
		t.Fatalf("the released manifest is version %d, want 23", releasedVersion)
	}
	for element, versions := range embedded.versions {
		if versions.Since > releasedVersion {
			continue
		}
		known, declared := released.versions[element]
		switch {
		case !declared:
			t.Errorf("%s has since %d, but released schema version %d does not know it: a released server admits a document holding it as fully known and a write there drops it",
				element, versions.Since, releasedVersion)
		case known.Since != versions.Since:
			t.Errorf("%s has since %d, and released schema version %d gives it since %d", element, versions.Since, releasedVersion, known.Since)
		}
	}

	// The same contract on one document, as a released server reads it.
	tree, err := Parse(defectTask)
	if err != nil {
		t.Fatalf("read a stored task with a defect reference: %v", err)
	}
	declared := DocumentSince(tree)
	restore, err := UseManifestForTest(raw)
	if err != nil {
		t.Fatalf("install the released manifest: %v", err)
	}
	defer restore()
	if err := AdmitDeclared(declared); !errors.Is(err, ErrSchema) || !errors.Is(err, ErrUnknownElement) {
		t.Errorf("a released schema-%d server admits a document holding plan_task.fixes_defect, which declares schema version %d, as fully known (got %v); it serves the page writable and a write drops the field",
			releasedVersion, declared, err)
	}
}
