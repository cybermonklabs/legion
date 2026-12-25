package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

func TestContractReleaseAdmission(t *testing.T) {
	for _, row := range []struct {
		name, sql, previous, want string
		changes                   []contractstore.Change
	}{
		{"expansion", "alter table entries add column label text", "legion-envoy-v45.0.3", "", nil},
		{"missing contract", "alter table entries drop column label", "legion-envoy-v45.0.3", "needs -- contract:", []contractstore.Change{{Table: "entries", Column: "label", Kind: "dropped"}}},
		{"released", "-- contract: legion-envoy-v45.0.2\nalter table entries drop column label", "legion-envoy-v45.0.3", "", []contractstore.Change{{Table: "entries", Column: "label", Kind: "dropped"}}},
		{"future release", "-- contract: legion-envoy-v45.1.0\nalter table entries drop column label", "legion-envoy-v45.0.3", "newer than pinned", []contractstore.Change{{Table: "entries", Column: "label", Kind: "dropped"}}},
		{"whole-file squawk exemption", "-- squawk-ignore-file\nalter table entries add column label text", "legion-envoy-v45.0.3", "squawk-ignore-file", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := strings.Join(contractRefusals("migration.up.sql", row.sql, row.changes, row.previous), "\n")
			if row.want == "" && got != "" || row.want != "" && !strings.Contains(got, row.want) {
				t.Fatalf("refusal = %q, want %q", got, row.want)
			}
		})
	}
}
