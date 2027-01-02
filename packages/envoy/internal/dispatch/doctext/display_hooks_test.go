//go:build testhooks

package doctext_test

import (
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAReaderSharesNoCallThatBeganUnderAnEarlierInstallOfItsSchema(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
		first := pmdoc.ServedSchema()
		display, gate := gatedDisplay(displayLimits)
		ask := func() {
			go func() { _, _ = display.ForAnswer().Trees(t.Context(), textsOf(t, "shared")) }()
			synctest.Wait()
		}
		ask()
		ask()
		if gate.Running() != 1 {
			t.Errorf("%d calls run for one text under one schema, want 1", gate.Running())
		}
		pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
		pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
		if again := pmdoc.ServedSchema(); again.Digest() != first.Digest() || again.Serial() == first.Serial() {
			t.Fatalf("the installs have the digests %s and %s and the serials %d and %d, want one digest and two serials", first.Digest(), again.Digest(), first.Serial(), again.Serial())
		}
		ask()
		if gate.Running() != 2 {
			t.Errorf("%d calls run, want the reader after the installs to share none", gate.Running())
		}
		gate.Open()
	})
}
