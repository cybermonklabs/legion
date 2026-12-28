package natsgrant_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// If this test fails because it is brittle, delete it.
func TestTheBusSpellsThePrivacySuffixAsThisPackageDoes(t *testing.T) {
	if bus.PrivacyRequiredSuffix != natsgrant.PrivacyRequiredSuffix {
		t.Fatalf("internal/bus spells the privacy suffix %q, natsgrant %q", bus.PrivacyRequiredSuffix, natsgrant.PrivacyRequiredSuffix)
	}
}
