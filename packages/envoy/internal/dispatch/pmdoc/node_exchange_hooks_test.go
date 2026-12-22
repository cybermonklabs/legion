//go:build testhooks

package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// An element a build reads but may not create is read from an exchange as the tree holds it; the
// write path, not the codec, refuses to create it. A build of 18 reads plan_role and check's
// ci_repo and creates neither, which version 19 creates.
//
//nolint:paralleltest // it installs the process-wide manifest of the build before the raise to 19.
func TestAStagedElementOfAnExchangeIsDataAndCreatingItIsTheWriters(t *testing.T) {
	restore, err := UseManifestForTest(manifestAsOf(t, 18))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	minted := 0
	doc, err := ParseWithBlockIDs(":::plan_role{#prober type=\"testing\" model=\"listed-model\"}\nProbe the change.\n:::\n\n:::check{#k1 ci_repo=\"acme/widgets\"}\nRuns in CI.\n:::\n", func() string {
		minted++
		return fmt.Sprintf("b-%d", minted)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, read := roundTripExchange(t, "the staged elements", doc)
	canonical, err := Render(read.Doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseForWrite(canonical, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "cannot write it yet") {
		t.Errorf("a write of the staged elements read from an exchange: ParseForWrite = %v, want the refusal of an element this build cannot write yet", err)
	}
}
