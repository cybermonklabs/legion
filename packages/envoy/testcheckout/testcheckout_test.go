package testcheckout_test

import (
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

func TestRevisionPrefersTheTestedCheckout(t *testing.T) {
	for _, test := range []struct {
		name, tested, github, fallback, want string
	}{
		{"CI checkout before merge commit", " checkout-head ", "merge-head", "driver-identity", "checkout-head"},
		{"checkout without GitHub revision", "checkout-head", "", "driver-identity", "checkout-head"},
		{"remote runner checkout", "", " runner-head ", "driver-identity", "runner-head"},
		{"blank checkout uses runner revision", " \t", "runner-head", "driver-identity", "runner-head"},
		{"no checkout revision keeps driver identity", "", " \t", "driver-identity", "driver-identity"},
		{"fallback keeps whitespace", "", "", " driver-identity \t", " driver-identity \t"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("TESTED_SHA", test.tested)
			t.Setenv("GITHUB_SHA", test.github)
			if got := testcheckout.Revision(test.fallback); got != test.want {
				t.Fatalf("revision = %q, want %q", got, test.want)
			}
		})
	}
}
