package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// Both queries the run times are read from the source Dispatch runs, never copied here, so neither
// can drift from the code under measurement.

func cieventsFile(file string) string {
	return filepath.Join("..", "..", "..", "internal", "dispatch", "cievents", file)
}

func TestTheStepsQueryIsReadFromDueNeeds(t *testing.T) {
	query, err := stepQuery(cieventsFile("repair.go"))
	if err != nil {
		t.Fatalf("read the step's query: %v", err)
	}
	if !strings.HasPrefix(query, stepQueryPrefix) {
		t.Errorf("the step's query begins %.60q, want the prefix pg_stat_statements is matched by, %q", query, stepQueryPrefix)
	}
}

func TestTheGaveUpGapsQueryIsReadFromReadGaveUp(t *testing.T) {
	query, err := gaveUpQuery(cieventsFile("record.go"))
	if err != nil {
		t.Fatalf("read the gave-up gap's query: %v", err)
	}
	for _, want := range []string{"ci_repair_needs", "gave_up_at"} {
		if !strings.Contains(query, want) {
			t.Errorf("the gave-up gap's query %.80q does not name %q", query, want)
		}
	}
}

func TestAQueryOfANameTheSourceDoesNotHoldIsAnError(t *testing.T) {
	if _, err := queryIn(cieventsFile("record.go"), "noSuchFunction", "ci_repair_needs"); err == nil {
		t.Error("a function the source does not hold read as a query")
	}
}
