package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

func TestTargetSelectorsAreReadBeforeTheyCanBeCreated(t *testing.T) {
	// Not parallel: it installs the previous and next build's manifests.
	for _, name := range []string{"ci_target", "ci_test", "ci_config"} {
		element := Element{Kind: AttributeElement, Block: "check", Name: name}
		if versions, present := element.Versions(); !present || versions.Since != 16 || versions.CreatableSince != 17 {
			t.Fatalf("%s versions=%+v present=%v, want readable 16 and creatable 17", name, versions, present)
		}
	}
	const markdown = ":::check{#target ci_target=\"@@//example:checks_test\" ci_test=\"TestA/sub\" ci_config=\"race\" negative_control=\"Make the case fail.\"}\nThe case passes.\n:::\n"
	stored, err := Parse(markdown)
	if err != nil {
		t.Fatalf("read staged selectors: %v", err)
	}
	if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) {
		t.Fatalf("create staged selectors: %v, want schema refusal", err)
	}
	if _, err := ParseForWrite(markdown+"\nMore.\n", stored); err != nil {
		t.Fatalf("edit beside stored selectors: %v", err)
	}
	previous, err := ManifestAsOfForTest(15)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := UseManifestForTest(previous)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(markdown); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("previous build reading selectors: %v, want unknown content refusal", err)
	}
	restore()
	next, err := ManifestAsOfForTest(17)
	if err != nil {
		t.Fatal(err)
	}
	restore, err = UseManifestForTest(next)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	written, err := ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatalf("next build creates selectors: %v", err)
	}
	rendered, err := Render(written)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, `ci_target="@@//example:checks_test"`) {
		t.Fatal("round trip changed the stored selector spelling")
	}
	if !strings.Contains(rendered, `ci_config="race"`) {
		t.Fatal("round trip lost the stored configuration selector")
	}
}
