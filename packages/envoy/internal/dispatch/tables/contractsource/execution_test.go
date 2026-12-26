package contractsource

import (
	"slices"
	"testing"
)

func TestAnalyzeRequiresEffectiveExecutorEvidence(t *testing.T) {
	manifest, err := Analyze(thinProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range manifest.Sites {
		if site.Location.Function != "example.com/contractsource/thin/execution.Read" {
			continue
		}
		if !slices.Contains(site.Statements, "select id from entries") {
			t.Fatalf("unresolved receiver lost the supplied SQL statement: %+v", site)
		}
		if len(site.Unknown) == 0 {
			t.Fatalf("unresolved receiver was accepted as executing its argument unchanged: %+v", site)
		}
		return
	}
	t.Fatal("interface execution disappeared from analysis")
}

func TestCapturedExecutionValueRetainsKnownCallsAndEscapes(t *testing.T) {
	manifest, err := Analyze(thinProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name    string
		unknown bool
	}{{"captured", false}, {"escaped", true}, {"escapedInClosure", true}} {
		t.Run(row.name, func(t *testing.T) {
			for _, site := range manifest.Sites {
				if site.Key.Kind != InventoryFunctionValue || site.Key.Target.Name != "Exec" ||
					site.Key.Declaration.Name != row.name {
					continue
				}
				if (len(site.Unknown) != 0) != row.unknown {
					t.Fatalf("captured execution value has incorrect caller coverage: %+v; unknown=%t", site, row.unknown)
				}
				return
			}
			t.Fatal("execution method value disappeared")
		})
	}
}
