package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

func TestTargetSelectorsAreReadBeforeTheyCanBeCreated(t *testing.T) {
	// Not parallel: it installs the reader and pre-reader builds' manifests.
	for _, name := range []string{"ci_target", "ci_test", "ci_config"} {
		element := Element{Kind: AttributeElement, Block: "check", Name: name}
		if versions, present := element.Versions(); !present || versions.Since != 16 || versions.CreatableSince != 17 {
			t.Fatalf("%s versions=%+v present=%v, want readable 16 and creatable 17", name, versions, present)
		}
	}
	const markdown = ":::check{#target ci_target=\"@@//example:checks_test\" ci_test=\"TestA/sub\" ci_config=\"race\" negative_control=\"Make the case fail.\"}\nThe case passes.\n:::\n"
	reader, err := ManifestAsOfForTest(16)
	if err != nil {
		t.Fatal(err)
	}
	restoreReader, err := UseManifestForTest(reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restoreReader)
	stored, err := Parse(markdown)
	if err != nil {
		t.Fatalf("read staged selectors: %v", err)
	}
	// The refusal names the first selector in the order the check declares, the order its markdown
	// renders, on every write: the block's values are a map, whose order changes between reads.
	first := Element{Kind: AttributeElement, Block: "check", Name: "ci_target"}.String()
	for range 64 {
		if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), first) {
			t.Fatalf("create staged selectors: %v, want schema refusal naming %s", err, first)
		}
	}
	if _, err := ParseForWrite(markdown+"\nMore.\n", stored); err != nil {
		t.Fatalf("edit beside stored selectors: %v", err)
	}
	restoreReader()
	previous, err := ManifestAsOfForTest(15)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := UseManifestForTest(previous)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if _, err := Parse(markdown); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("previous build reading selectors: %v, want unknown content refusal", err)
	}
	restore()
	written, err := ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatalf("current build creates selectors: %v", err)
	}
	rendered, err := Render(written)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, `ci_target="@@//example:checks_test"`) {
		t.Fatal("round trip changed the stored selector spelling")
	}
	if !strings.Contains(rendered, `ci_test="TestA/sub"`) {
		t.Fatal("round trip changed the stored test-case spelling")
	}
	if !strings.Contains(rendered, `ci_config="race"`) {
		t.Fatal("round trip lost the stored configuration selector")
	}
}
