package dispatchboundary

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestDispatchBoundary(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer,
		envoy+"internal/dispatch/delivery",
		envoy+"internal/dispatch/evals/independent/cmd",
		envoy+"cmd/dispatch-seed",
	)
}

func TestAllowanceNamesOneImportOrHandle(t *testing.T) {
	for _, tt := range []struct {
		kind, name, issue string
		want              bool
	}{
		{"import", bus, "dispatch://INFRA-1", true},
		{"import", bus + "/*", "dispatch://INFRA-1", false},
		{"import", bus, "*", false},
		{"handle", "bus.Client.JS", "dispatch://INFRA-1", true},
		{"handle", "bus.Client.*", "dispatch://INFRA-1", false},
	} {
		if got := validAllowance(tt.kind, tt.name, tt.issue); got != tt.want {
			t.Errorf("validAllowance(%q, %q, %q) = %t, want %t", tt.kind, tt.name, tt.issue, got, tt.want)
		}
	}
}

func TestSharedPRTextAllowsOnlyTheContractPackage(t *testing.T) {
	for _, tt := range []struct {
		path string
		want bool
	}{
		{internal + "prtext", true},
		{internal + "prtext/sub", false},
		{internal + "bus", false},
	} {
		if got := allowsImport(tt.path); got != tt.want {
			t.Errorf("allowsImport(%q) = %t, want %t", tt.path, got, tt.want)
		}
	}
}
